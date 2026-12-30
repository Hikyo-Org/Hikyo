package isolation

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// This is the real router, CSRF gate, form decoder, admission controller and
// datastore. Time is controlled; no protocol or authorization handler is mocked.
func TestCLILoginDeviceWireAdmission(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		admin := oidcAdmin(t, db)
		auth := admin.auth
		ctx := t.Context()
		clock := time.Now().UTC()
		auth.Now = func() time.Time { return clock }
		browser, err := auth.LocalLogin(ctx, "oidc-admin", admin.password, service.ArtifactBrowser)
		if err != nil {
			t.Fatal(err)
		}
		limiter, err := admission.New(admission.Config{ArgonMemoryKiB: crypto.PasswordFloor.MemoryKiB, Now: func() time.Time { return clock }})
		if err != nil {
			t.Fatal(err)
		}
		// The browser's own password sign-in comes from the same address and
		// spends the same window as the rest of the flow.
		auth.Admission = limiter
		srv := httptest.NewServer(server.New(&server.API{Auth: auth, Admission: limiter}, nil))
		t.Cleanup(srv.Close)
		call := func(path, body, content string, cookie bool) (int, http.Header, []byte) {
			t.Helper()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+api.PathPrefix+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", content)
			if cookie {
				req.AddCookie(&http.Cookie{Name: "__Host-hikyo", Value: browser.SessionToken})
				req.AddCookie(&http.Cookie{Name: "__Host-hikyo-csrf", Value: browser.CSRFToken})
				req.Header.Set("X-Hikyo-CSRF", browser.CSRFToken)
			}
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			raw, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if err := api.ValidateResponse(req, resp.StatusCode, resp.Header, raw); err != nil {
				t.Fatalf("%s status%d invalid response: %v\n%s", path, resp.StatusCode, err, raw)
			}
			return resp.StatusCode, resp.Header, raw
		}
		get := func(path string) (int, http.Header, []byte) {
			t.Helper()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+api.PathPrefix+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(&http.Cookie{Name: "__Host-hikyo", Value: browser.SessionToken})
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			raw, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if err := api.ValidateResponse(req, resp.StatusCode, resp.Header, raw); err != nil {
				t.Fatalf("%s status%d invalid response: %v\n%s", path, resp.StatusCode, err, raw)
			}
			return resp.StatusCode, resp.Header, raw
		}
		for _, bad := range []struct{ path, body, content string }{
			{"/auth/cli-login/device/start", "", "application/x-www-form-urlencoded"},
			{"/auth/cli-login/device/start", "client_id=other", "application/x-www-form-urlencoded"},
			{"/auth/cli-login/device/start", "client_id=hikyo-cli&client_id=other", "application/x-www-form-urlencoded"},
			{"/auth/cli-login/device/start", `{"client_id":"hikyo-cli"}`, "application/json"},
			{"/auth/cli-login/device/token", "device_code=wrong&client_id=hikyo-cli", "application/x-www-form-urlencoded"},
			{"/auth/cli-login/device/token", "device_code=wrong&client_id=hikyo-cli&grant_type=other", "application/x-www-form-urlencoded"},
			{"/auth/cli-login/device/token", "device_code=wrong&client_id=other&grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Adevice_code", "application/x-www-form-urlencoded"},
			{"/auth/cli-login/device/token", "device_code=wrong&client_id=hikyo-cli&grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Adevice_code&grant_type=other", "application/x-www-form-urlencoded"},
		} {
			status, _, raw := call(bad.path, bad.body, bad.content, false)
			if status != 400 {
				t.Fatalf("malformed device request accepted for %s (%s): status%d body%s", bad.path, bad.body, status, raw)
			}
		}
		status, headers, raw := call("/auth/cli-login/device/start", "client_id=hikyo-cli", "application/x-www-form-urlencoded", false)
		if status != 200 || headers.Get("Cache-Control") != "no-store" || headers.Get("Pragma") != "no-cache" {
			t.Fatalf("start status%d headers%v body%s", status, headers, raw)
		}
		var start apigen.CLIDeviceStart
		if err := json.Unmarshal(raw, &start); err != nil {
			t.Fatal(err)
		}
		if start.ExpiresIn != 900 || start.Interval != 5 {
			t.Fatalf("RFC start %+v", start)
		}
		body := url.Values{"client_id": {"hikyo-cli"}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {start.DeviceCode}}.Encode()
		// One honest login from one address: three minutes of polling at the
		// advertised interval, then the two reads and the approval the page
		// makes, none of it refused (#1788).
		pending := func() {
			t.Helper()
			status, _, raw := call("/auth/cli-login/device/token", body, "application/x-www-form-urlencoded", false)
			var poll apigen.CLIDeviceError
			if status != 400 || json.Unmarshal(raw, &poll) != nil || poll.Error != "authorization_pending" {
				t.Fatalf("poll status%d body%s", status, raw)
			}
		}
		for i := range 36 {
			clock = clock.Add(5 * time.Second)
			pending()
			// The sign-in lands in the last minute, beside the reads and approval.
			if i == 30 {
				signedIn, err := auth.LocalLogin(audit.WithContext(ctx, audit.Context{SourceIP: "127.0.0.1", Origin: audit.OriginAPI}), "oidc-admin", admin.password, service.ArtifactBrowser)
				if err != nil {
					t.Fatal(err)
				}
				browser = signedIn
			}
		}
		for range 2 {
			status, _, raw = get("/auth/cli-login/transactions/" + start.UserCode)
			if status != 200 {
				t.Fatalf("transaction status%d body%s", status, raw)
			}
		}
		approval, _ := json.Marshal(apigen.CLILoginApproveRequest{Reference: start.UserCode}, jsonwire.Stable)
		status, _, raw = call("/auth/cli-login/approve", string(approval), "application/json", true)
		if status != 200 {
			t.Fatalf("cookie approval status%d body%s", status, raw)
		}
		clock = clock.Add(5 * time.Second)
		status, headers, raw = call("/auth/cli-login/device/token", body, "application/x-www-form-urlencoded", false)
		if status != 200 || headers.Get("Cache-Control") != "no-store" {
			t.Fatalf("token status%d headers%v body%s", status, headers, raw)
		}
		var token apigen.CLIDeviceToken
		if err := json.Unmarshal(raw, &token); err != nil {
			t.Fatal(err)
		}
		if token.TokenType != "Bearer" || token.ExpiresIn <= 0 || token.Session.Artifact != "cli" || token.AccessToken == "" {
			t.Fatalf("RFC token metadata invalid")
		}
		if _, err := auth.Identity(ctx, token.AccessToken); err != nil {
			t.Fatal(err)
		}
		if _, err := auth.Identity(ctx, browser.SessionToken); err != nil {
			t.Fatalf("browser did not retain session: %v", err)
		}
	})
}

// What one address can still do in one minute. Before #1788 every request below
// drew on one window of 10. Starts and user-code guesses still do; only device
// token polls moved to a window of their own, of 30.
func TestCLILoginOneAddressBudgets(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		admin := oidcAdmin(t, db)
		auth := admin.auth
		ctx := t.Context()
		clock := time.Now().UTC()
		auth.Now = func() time.Time { return clock }
		browser, err := auth.LocalLogin(ctx, "oidc-admin", admin.password, service.ArtifactBrowser)
		if err != nil {
			t.Fatal(err)
		}
		limiter, err := admission.New(admission.Config{ArgonMemoryKiB: crypto.PasswordFloor.MemoryKiB, Now: func() time.Time { return clock }})
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(server.New(&server.API{Auth: auth, Admission: limiter}, nil))
		t.Cleanup(srv.Close)
		status := func(method, path, body, content string) int {
			t.Helper()
			req, err := http.NewRequestWithContext(ctx, method, srv.URL+api.PathPrefix+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			if content != "" {
				req.Header.Set("Content-Type", content)
			}
			req.AddCookie(&http.Cookie{Name: "__Host-hikyo", Value: browser.SessionToken})
			req.AddCookie(&http.Cookie{Name: "__Host-hikyo-csrf", Value: browser.CSRFToken})
			req.Header.Set("X-Hikyo-CSRF", browser.CSRFToken)
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			return resp.StatusCode
		}
		made, _, err := crypto.NewArtifact(crypto.ArtifactHandoffCode)
		if err != nil {
			t.Fatal(err)
		}
		poll := func() int {
			return status(http.MethodPost, "/auth/cli-login/device/token", url.Values{"client_id": {"hikyo-cli"}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {made}}.Encode(), "application/x-www-form-urlencoded")
		}
		start := func() int {
			return status(http.MethodPost, "/auth/cli-login/device/start", "client_id=hikyo-cli", "application/x-www-form-urlencoded")
		}
		guess := func() int {
			return status(http.MethodGet, "/auth/cli-login/transactions/ZZZZZZZZ", "", "")
		}
		approveGuess := func() int {
			return status(http.MethodPost, "/auth/cli-login/approve", `{"reference":"ZZZZZZZZ"}`, "application/json")
		}
		admitted := func(limit int, what string, request func() int) {
			t.Helper()
			for i := range limit {
				if got := request(); got == http.StatusTooManyRequests {
					t.Fatalf("%s %d refused inside the allowance", what, i+1)
				}
			}
			if got := request(); got != http.StatusTooManyRequests {
				t.Fatalf("%s %d: status%d, want 429", what, limit+1, got)
			}
		}
		// A user code is no device code: polling one finds no login.
		if got := status(http.MethodPost, "/auth/cli-login/device/token", "client_id=hikyo-cli&grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Adevice_code&device_code=ZZZZZZZZ", "application/x-www-form-urlencoded"); got != http.StatusBadRequest {
			t.Fatalf("poll with a user code: status%d", got)
		}
		for _, attempt := range []struct {
			what    string
			request func() int
		}{{"start", start}, {"user-code read", guess}, {"user-code approval", approveGuess}} {
			clock = clock.Add(time.Minute)
			admitted(admission.PerIPPerMinute, attempt.what, attempt.request)
			// The spent sign-in window holds for the other two, and buys no more.
			for _, other := range []func() int{start, guess, approveGuess} {
				if got := other(); got != http.StatusTooManyRequests {
					t.Fatalf("%s window reopened by another path: status%d", attempt.what, got)
				}
			}
			admitted(admission.PollPerIPPerMinute, "poll", poll)
			if got := start(); got != http.StatusTooManyRequests {
				t.Fatalf("polling reopened the sign-in window: status%d", got)
			}
		}
	})
}
