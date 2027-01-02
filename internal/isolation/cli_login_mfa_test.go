package isolation

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
	"github.com/Hikyo-Org/hikyo/internal/webauthntest"
)

// Exercise the actual router and cookie delivery, not just the service fork.
func TestCLILocalPasswordRequiresEnrolledFactor(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		admin := oidcAdmin(t, db)
		auth := admin.auth
		clock := time.Now().UTC()
		auth.Now = func() time.Time { return clock }
		srv := httptest.NewServer(server.New(&server.API{Auth: auth}, nil))
		defer srv.Close()
		post := cliMFAHTTP(t, srv)
		loginBody := `{"username":"oidc-admin","password":"` + admin.password + `"}`
		// The no-factor optional and required semantics remain available to CLI.
		for _, required := range []bool{false, true} {
			auth.SecondFactorRequired = required
			status, headers, raw := post("/auth/local/login", loginBody, service.LoginResult{})
			if status != 200 || headers.Get("Set-Cookie") != "" {
				t.Fatalf("unenrolled CLI status%d headers%v body%s", status, headers, raw)
			}
			var login apigen.LoginResult
			if err := json.Unmarshal(raw, &login); err != nil || login.SessionToken == nil {
				t.Fatalf("missing CLI token: %s %v", raw, err)
			}
			identity, err := auth.Identity(t.Context(), *login.SessionToken)
			if err != nil || identity.EnrolmentRequired != required {
				t.Fatalf("enrolment gate = %v, want %v: %v", identity.EnrolmentRequired, required, err)
			}
		}
		// Without a factor there is nothing to check a code against: it adds no assurance.
		status, _, raw := post("/auth/local/login", strings.TrimSuffix(loginBody, "}")+`,"totp_code":"123456"}`, service.LoginResult{})
		var unchecked apigen.LoginResult
		if status != 200 || json.Unmarshal(raw, &unchecked) != nil || unchecked.SessionToken == nil {
			t.Fatalf("unenrolled CLI with a code: %d %s", status, raw)
		}
		if id, err := auth.Identity(t.Context(), *unchecked.SessionToken); err != nil || !slices.Equal(id.Assurance.Factors, []string{"password"}) {
			t.Fatalf("an unchecked code raised the assurance: %v %v", id.Assurance.Factors, err)
		}
		uri, err := auth.EnrolTOTPStart(t.Context(), admin.token, admin.password)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := auth.EnrolTOTPConfirm(t.Context(), admin.token, totpCode(t, uri, clock)); err != nil {
			t.Fatal(err)
		}
		for _, required := range []bool{false, true} {
			auth.SecondFactorRequired = required
			before := queryInt(t, db, "SELECT COUNT(*) FROM sessions")
			audits := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type='auth.login' AND outcome='failure'")
			status, headers, raw := post("/auth/local/login", loginBody, service.LoginResult{})
			if status != 400 || headers.Get("Set-Cookie") != "" {
				t.Fatalf("enrolled CLI status%d, want refusal", status)
			}
			if code, detail := wireRefusal(t, raw); code != "cli_login_factor_required" || !strings.Contains(detail, "--device") {
				t.Fatalf("enrolled CLI refusal = %q %q, want device guidance", code, detail)
			}
			if queryInt(t, db, "SELECT COUNT(*) FROM sessions") != before {
				t.Fatal("refused login minted session")
			}
			if queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type='auth.login' AND outcome='failure'") != audits+1 {
				t.Fatal("MFA refusal audit was rolled back")
			}
		}
		status, headers, _ := post("/auth/local/login", `{"username":"oidc-admin","password":"incorrect password"}`, service.LoginResult{})
		if status != 401 || headers.Get("Set-Cookie") != "" {
			t.Fatalf("bad password disclosed enrollment: status%d", status)
		}
		// The existing challenge still produces cookies only, even if a CLI
		// client attempts to select another artifact at completion.
		status, _, raw = post("/auth/local/login", strings.TrimSuffix(loginBody, "}")+`,"artifact":"browser"}`, service.LoginResult{})
		var challenge apigen.LoginChallenge
		if status != 202 || json.Unmarshal(raw, &challenge) != nil {
			t.Fatalf("browser challenge: %d %s", status, raw)
		}
		clock = clock.Add(30 * time.Second)
		status, _, _ = post("/auth/login/challenge/"+string(challenge.ChallengeId)+"/totp", `{"code":"`+totpCode(t, uri, clock)+`","artifact":"cli"}`, service.LoginResult{})
		if status != 400 {
			t.Fatalf("finish accepted artifact override: %d", status)
		}
		status, headers, raw = post("/auth/login/challenge/"+string(challenge.ChallengeId)+"/totp", `{"code":"`+totpCode(t, uri, clock)+`"}`, service.LoginResult{})
		var browser apigen.LoginResult
		if status != 200 || headers.Get("Set-Cookie") == "" || json.Unmarshal(raw, &browser) != nil || browser.SessionToken != nil || browser.Session.Artifact != "browser" {
			t.Fatalf("browser finish artifact leaked: %d %v %s", status, headers, raw)
		}
	})
}

func TestCLILocalPasswordWithPasskeyUsesBrowser(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		admin := bootstrapWebAuthnAdmin(t, db)
		auth := admin.auth
		dev := webauthntest.New(waRPID, waOrigin)
		enrolPasskey(t, auth, t.Context(), admin.token, waPassword, dev)
		srv := httptest.NewServer(server.New(&server.API{Auth: auth}, nil))
		defer srv.Close()
		sessions := queryInt(t, db, "SELECT COUNT(*) FROM sessions")
		for i, code := range []string{"", `,"totp_code":"123456"`} {
			status, headers, raw := cliMFAHTTP(t, srv)("/auth/local/login", `{"username":"`+waAdmin+`","password":"`+waPassword+`"`+code+`}`, service.LoginResult{})
			if status != 400 || headers.Get("Set-Cookie") != "" {
				t.Fatalf("passkey-enrolled CLI status%d, want refusal", status)
			}
			if code, detail := wireRefusal(t, raw); code != "bad_request" || !strings.Contains(detail, "only passkeys") || !strings.Contains(detail, "--device") {
				t.Fatalf("passkey-enrolled CLI refusal = %q %q, want device guidance", code, detail)
			}
			if n := loginFailures(t, db, "second-factor-required"); n != int64(i+1) {
				t.Fatalf("%d passkey refusals left %d failure rows", i+1, n)
			}
		}
		if queryInt(t, db, "SELECT COUNT(*) FROM sessions") != sessions {
			t.Fatal("a refused sign-in minted a session")
		}
	})
}

func TestCLIHandoffPreservesProviderAssuranceWithLocalFactor(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"oidc", "oauth2"} {
		t.Run(kind, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				h, browser, establish := socialCredentialFixture(t, db, kind)
				browser, err := establish(browser.SessionToken)
				if err != nil {
					t.Fatal(err)
				}
				now := time.Now().UTC()
				h.auth.Now = func() time.Time { return now }
				uri, err := h.auth.EnrolTOTPStart(t.Context(), browser.SessionToken, "")
				if err != nil {
					t.Fatal(err)
				}
				browser, err = h.auth.EnrolTOTPConfirm(t.Context(), browser.SessionToken, totpCode(t, uri, now))
				if err != nil {
					t.Fatal(err)
				}
				if browser.Assurance.Method == service.MethodLocalPassword || len(browser.Assurance.Factors) != 1 {
					t.Fatal("fixture did not retain single-factor provider assurance")
				}
				srv := httptest.NewServer(server.New(&server.API{Auth: h.auth}, nil))
				defer srv.Close()
				post := cliMFAHTTP(t, srv)
				start, verifier := loginStart(t, h.auth, cliLoginState())
				status, _, raw := post("/auth/cli-login/approve", `{"reference":"`+start.State+`"}`, browser)
				var approved apigen.CLILoginApproved
				if status != 200 || json.Unmarshal(raw, &approved) != nil {
					t.Fatalf("provider approval status%d", status)
				}
				body, err := json.Marshal(apigen.CLILoginRedeemRequest{Code: approved.Code, PkceVerifier: verifier, RedirectUri: loginRedirect}, jsonwire.Stable)
				if err != nil {
					t.Fatal(err)
				}
				status, _, raw = post("/auth/cli-login/redeem", string(body), service.LoginResult{})
				var cli apigen.LoginResult
				if status != 200 || json.Unmarshal(raw, &cli) != nil || cli.SessionToken == nil {
					t.Fatalf("provider redemption status%d", status)
				}
				id, err := h.auth.Identity(t.Context(), *cli.SessionToken)
				if err != nil || id.Assurance.Method != browser.Assurance.Method || authz.AdequateAssurance(authz.Assurance{Method: id.Assurance.Method, Factors: id.Assurance.Factors}) {
					t.Fatalf("provider assurance changed: %v", err)
				}
				if sessionProviderProvenance(t, db, cli.Session.Id) != sessionProviderProvenance(t, db, browser.SessionID) {
					t.Fatal("provider provenance changed")
				}
			})
		})
	}
}

func cliMFAHTTP(t *testing.T, srv *httptest.Server) func(string, string, service.LoginResult) (int, http.Header, []byte) {
	t.Helper()
	return func(path, body string, browser service.LoginResult) (int, http.Header, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+api.PathPrefix+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if browser.SessionToken != "" {
			req.AddCookie(&http.Cookie{Name: "__Host-hikyo", Value: browser.SessionToken})
			req.AddCookie(&http.Cookie{Name: "__Host-hikyo-csrf", Value: browser.CSRFToken})
			req.Header.Set("X-Hikyo-CSRF", browser.CSRFToken)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if err := api.ValidateResponse(req, resp.StatusCode, resp.Header, raw); err != nil {
			t.Fatalf("%s invalid response: %v", path, err)
		}
		return resp.StatusCode, resp.Header, raw
	}
}

func TestCLIHandoffRechecksEnrolledFactor(t *testing.T) {
	t.Parallel()
	for _, transport := range []string{"loopback", "device"} {
		for _, enrolAfterApproval := range []bool{false, true} {
			name := transport + "/enrol-before-approval"
			if enrolAfterApproval {
				name = transport + "/enrol-after-approval"
			}
			t.Run(name, func(t *testing.T) {
				forEngines(t, func(t *testing.T, db *store.DB) {
					admin := oidcAdmin(t, db)
					auth := admin.auth
					clock := time.Now().UTC()
					auth.Now = func() time.Time { return clock }
					browser, err := auth.LocalLogin(t.Context(), "oidc-admin", admin.password, service.ArtifactBrowser)
					if err != nil {
						t.Fatal(err)
					}
					srv := httptest.NewServer(server.New(&server.API{Auth: auth}, nil))
					defer srv.Close()
					post := cliMFAHTTP(t, srv)
					expired, _ := loginStart(t, auth, strings.Repeat("E", 43))
					clock = clock.Add(service.CLILoginLifetime + time.Second)
					uri, err := auth.EnrolTOTPStart(t.Context(), browser.SessionToken, admin.password)
					if err != nil {
						t.Fatal(err)
					}
					start, verifier := loginStart(t, auth, cliLoginState())
					reference := start.State
					if transport == "device" {
						start, err = auth.StartCLILogin(t.Context(), "device", "", "", "")
						if err != nil {
							t.Fatal(err)
						}
						reference = start.UserCode
					}
					approve := func() (int, []byte) {
						status, _, raw := post("/auth/cli-login/approve", `{"reference":"`+reference+`"}`, browser)
						return status, raw
					}
					var approved apigen.CLILoginApproved
					if enrolAfterApproval {
						status, raw := approve()
						if status != 200 || json.Unmarshal(raw, &approved) != nil {
							t.Fatalf("approve before enrol: %d %s", status, raw)
						}
					}
					if enrolAfterApproval {
						// Ordinary enrollment revokes the browser and cascades the
						// handoff. Promote the real pending fixture through its store
						// seam without revocation to prove the live inventory guard
						// independently of that existing invalidation defense.
						err = tx.Write(t.Context(), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
							account, err := az.AccountByPrincipal(ctx, admin.boot.PrincipalID)
							if err != nil {
								return err
							}
							pending, err := az.PendingTOTP(ctx, account.ID)
							if err != nil {
								return err
							}
							promoted, err := az.ConfirmTOTP(ctx, pending.ID, pending.RowVersion, clock.Unix()/30, clock)
							if err != nil {
								return err
							}
							if !promoted {
								return errors.New("fixture factor promotion lost")
							}
							return nil
						})
						if err != nil {
							t.Fatal(err)
						}
					} else {
						// Enrollment reissues a live password-only acting browser.
						browser, err = auth.EnrolTOTPConfirm(t.Context(), browser.SessionToken, totpCode(t, uri, clock))
						if err != nil {
							t.Fatal(err)
						}
					}
					before := queryInt(t, db, "SELECT COUNT(*) FROM sessions")
					if !enrolAfterApproval {
						status, raw := approve()
						var refusal apigen.Error
						if err := json.Unmarshal(raw, &refusal); err != nil {
							t.Fatal(err)
						}
						if status != 400 || refusal.Error.Code != "cli_login_factor_required" || !strings.Contains(string(raw), "Complete your enrolled authenticator or passkey") {
							t.Fatalf("weak browser approved after enrolment: %d %s", status, raw)
						}
						for _, invalid := range []string{strings.Repeat("Z", 43), expired.State} {
							status, _, _ := post("/auth/cli-login/approve", `{"reference":"`+invalid+`"}`, browser)
							if status != 403 {
								t.Fatalf("invalid or expired reference disclosed assurance requirement: %d", status)
							}
						}
						if queryInt(t, db, "SELECT COUNT(*) FROM sessions") != before {
							t.Fatal("weak approval minted a session")
						}
						// Recover through the browser's actual logout and password +
						// TOTP HTTP ceremonies, preserving the pending CLI reference.
						status, _, _ = post("/auth/logout", "", browser)
						if status != 204 {
							t.Fatalf("logout: %d", status)
						}
						status, _, raw = post("/auth/local/login", `{"username":"oidc-admin","password":"`+admin.password+`","artifact":"browser"}`, service.LoginResult{})
						var challenge apigen.LoginChallenge
						if status != 202 || json.Unmarshal(raw, &challenge) != nil {
							t.Fatalf("recovery sign-in: %d", status)
						}
						clock = clock.Add(30 * time.Second)
						status, headers, raw := post("/auth/login/challenge/"+string(challenge.ChallengeId)+"/totp", `{"code":"`+totpCode(t, uri, clock)+`"}`, service.LoginResult{})
						var completed apigen.LoginResult
						if status != 200 || json.Unmarshal(raw, &completed) != nil || completed.SessionToken != nil {
							t.Fatalf("recovery factor: %d", status)
						}
						browser = service.LoginResult{}
						for _, cookie := range (&http.Response{Header: headers}).Cookies() {
							if cookie.Name == "__Host-hikyo" {
								browser.SessionToken = cookie.Value
							}
							if cookie.Name == "__Host-hikyo-csrf" {
								browser.CSRFToken = cookie.Value
							}
						}
						if browser.SessionToken == "" || browser.CSRFToken == "" {
							t.Fatal("browser recovery omitted cookies")
						}
						status, raw = approve()
						if status != 200 || json.Unmarshal(raw, &approved) != nil {
							t.Fatalf("approval after MFA: %d", status)
						}
						var cli service.LoginResult
						if transport == "loopback" {
							cli, err = auth.RedeemCLILogin(t.Context(), approved.Code, verifier, loginRedirect)
						} else {
							var attempt service.CLIDeviceAttempt
							attempt, err = auth.PollCLIDevice(t.Context(), start.DeviceCode)
							if attempt.Status != "" {
								t.Fatalf("device recovery status: %s", attempt.Status)
							}
							cli = attempt.Login
						}
						if err != nil || cli.Artifact != service.ArtifactCLI || cli.SessionToken == "" || cli.Assurance.Method != service.MethodLocalPassword || len(cli.Assurance.Factors) != 2 {
							t.Fatalf("recovered CLI assurance: %v", err)
						}
						if queryInt(t, db, "SELECT COUNT(*) FROM reauth_windows WHERE session_id='"+cli.SessionID+"'") != 0 {
							t.Fatal("login recovery granted operation proof")
						}
						return
					} else if transport == "loopback" {
						body, err := json.Marshal(apigen.CLILoginRedeemRequest{Code: approved.Code, PkceVerifier: verifier, RedirectUri: loginRedirect}, jsonwire.Stable)
						if err != nil {
							t.Fatal(err)
						}
						status, headers, raw := post("/auth/cli-login/redeem", string(body), service.LoginResult{})
						if status != 403 || headers.Get("Set-Cookie") != "" {
							t.Fatalf("weak snapshot redeemed: %d %s", status, raw)
						}
					} else {
						clock = clock.Add(6 * time.Second)
						req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+api.PathPrefix+"/auth/cli-login/device/token", strings.NewReader("client_id=hikyo-cli&grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Adevice_code&device_code="+start.DeviceCode))
						if err != nil {
							t.Fatal(err)
						}
						req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
						resp, err := srv.Client().Do(req)
						if err != nil {
							t.Fatal(err)
						}
						raw, err := io.ReadAll(resp.Body)
						resp.Body.Close()
						if err != nil {
							t.Fatal(err)
						}
						if err := api.ValidateResponse(req, resp.StatusCode, resp.Header, raw); err != nil {
							t.Fatal(err)
						}
						if resp.StatusCode != 400 || !strings.Contains(string(raw), "access_denied") {
							t.Fatalf("weak device snapshot redeemed: %d %s", resp.StatusCode, raw)
						}
					}
					if queryInt(t, db, "SELECT COUNT(*) FROM sessions") != before {
						t.Fatal("weak handoff minted a session")
					}
				})
			})
		}
	}
}

// wireRefusal decodes the code and detail of a refused request.
func wireRefusal(t *testing.T, raw []byte) (string, string) {
	t.Helper()
	var refusal apigen.Error
	if err := json.Unmarshal(raw, &refusal); err != nil || refusal.Error.Detail == nil {
		t.Fatalf("not a refusal with a detail: %s %v", raw, err)
	}
	return string(refusal.Error.Code), *refusal.Error.Detail
}

// loginFailures counts the failed sign-in rows with one cause.
func loginFailures(t *testing.T, db *store.DB, cause string) int64 {
	t.Helper()
	return queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type='auth.login' AND outcome='failure' AND CAST(payload AS TEXT) LIKE '%\""+cause+"\"%'")
}

// `login --local` with an authenticator code (#1783): password+totp assurance,
// one use per time step, and both backoffs on wrong codes.
func TestCLILocalPasswordWithAuthenticatorCode(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		admin := oidcAdmin(t, db)
		auth := admin.auth
		clock := time.Now().UTC()
		auth.Now = func() time.Time { return clock }
		// The backoffs run on the same clock. The per-address allowance is raised,
		// so it cannot be the limit that answers 429 here.
		limiter, err := admission.New(admission.Config{ArgonMemoryKiB: crypto.PasswordFloor.MemoryKiB, PerIPPerMinute: 1000, Now: auth.Now})
		if err != nil {
			t.Fatal(err)
		}
		auth.Admission = limiter
		srv := httptest.NewServer(server.New(&server.API{Auth: auth}, nil))
		defer srv.Close()
		post := cliMFAHTTP(t, srv)
		uri, err := auth.EnrolTOTPStart(t.Context(), admin.token, admin.password)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := auth.EnrolTOTPConfirm(t.Context(), admin.token, totpCode(t, uri, clock)); err != nil {
			t.Fatal(err)
		}
		login := func(password, extra string) (int, []byte) {
			status, headers, raw := post("/auth/local/login", `{"username":"oidc-admin","password":"`+password+`"`+extra+`}`, service.LoginResult{})
			if headers.Get("Set-Cookie") != "" {
				t.Fatal("a CLI sign-in set a cookie")
			}
			return status, raw
		}
		withCode := func(code string) string { return `,"totp_code":"` + code + `"` }
		// expect signs in with the right password and requires one status and,
		// for a refusal with a cause, exactly one new failure row, with that cause.
		failures := func() int64 {
			return queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type='auth.login' AND outcome='failure'")
		}
		expect := func(what, extra string, want int, cause string) []byte {
			t.Helper()
			before, allBefore := int64(0), failures()
			if cause != "" {
				before = loginFailures(t, db, cause)
			}
			status, raw := login(admin.password, extra)
			if status != want {
				t.Fatalf("%s: %d %s, want %d", what, status, raw, want)
			}
			if cause != "" && (loginFailures(t, db, cause) != before+1 || failures() != allBefore+1) {
				t.Fatalf("%s did not leave exactly one failure row, %s", what, cause)
			}
			return raw
		}

		raw := expect("no code", "", 400, "second-factor-required")
		if code, detail := wireRefusal(t, raw); code != "cli_login_factor_required" || !strings.Contains(detail, "--device") || !strings.Contains(detail, "--as") {
			t.Fatalf("no code: %q %q", code, detail)
		}
		clock = clock.Add(30 * time.Second)
		code := totpCode(t, uri, clock)
		if status, _ := login("incorrect password", withCode(code)); status != 401 {
			t.Fatalf("wrong password with a right code = %d", status)
		}
		failed := "SELECT COUNT(*) FROM audit_instance_events WHERE type='auth.login' AND outcome='failure'"
		multi := "SELECT COUNT(*) FROM audit_instance_events WHERE type='auth.login' AND outcome='success' AND CAST(payload AS TEXT) LIKE '%multi-factor%'"
		before, multiBefore := queryInt(t, db, failed), queryInt(t, db, multi)
		raw = expect("right code", withCode(code), 200, "")
		if queryInt(t, db, failed) != before || queryInt(t, db, multi) != multiBefore+1 {
			t.Fatal("a sign-in carrying its code did not record exactly one multi-factor success")
		}
		var minted apigen.LoginResult
		if json.Unmarshal(raw, &minted) != nil || minted.SessionToken == nil {
			t.Fatalf("right code: %s", raw)
		}
		id, err := auth.Identity(t.Context(), *minted.SessionToken)
		if err != nil || !slices.Equal(id.Assurance.Factors, []string{"password", "totp"}) || id.Artifact != service.ArtifactCLI {
			t.Fatalf("assurance = %v %v: %v", id.Assurance.Factors, id.Artifact, err)
		}
		// The code is the instance step-up too, and opens no reauthentication window.
		setInstanceStepUp(t, db, true)
		if got := withheldFor(t, auth, t.Context(), *minted.SessionToken); got != "" {
			t.Fatalf("instance authority after a sign-in with its code is withheld: %s", got)
		}
		setInstanceStepUp(t, db, false)
		if n := queryInt(t, db, "SELECT COUNT(*) FROM reauth_windows"); n != 0 {
			t.Fatalf("the sign-in opened %d reauthentication windows", n)
		}
		expect("replayed code", withCode(code), 409, "second-factor-replayed")
		expect("browser with a code", withCode(code)+`,"artifact":"browser"`, 400, "")
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE CAST(payload AS TEXT) LIKE '%"+code+"%'"); n != 0 {
			t.Fatalf("the code reached %d audit rows", n)
		}

		clock = clock.Add(30 * time.Second)
		pending, err := auth.LocalLogin(t.Context(), "oidc-admin", admin.password, service.ArtifactBrowser)
		if err != nil || pending.Challenge == nil {
			t.Fatalf("login challenge: %v", err)
		}
		wrong := totpCode(t, uri, clock.Add(-10*time.Minute))
		sessions := queryInt(t, db, "SELECT COUNT(*) FROM sessions")
		// A wrong code charges the factor budget the browser challenge shares...
		crossings := "SELECT COUNT(*) FROM audit_instance_events WHERE type='auth.throttle_crossed'"
		crossed := queryInt(t, db, crossings)
		for range admission.FailuresBeforeBackoff + 1 {
			expect("wrong code", withCode(wrong), 401, "bad-second-factor")
		}
		// Both budgets cross on the same attempt, which leaves one event.
		if n := queryInt(t, db, crossings) - crossed; n != 1 {
			t.Fatalf("one attempt over both thresholds left %d crossing events, want 1", n)
		}
		if _, err := auth.LoginChallengeTOTP(t.Context(), pending.Challenge.ID, totpCode(t, uri, clock)); !errors.Is(err, admission.ErrOverloaded) {
			t.Fatalf("challenge after wrong CLI codes = %v, want overload", err)
		}
		// ...and the sign-in throttle: the password alone is held as well.
		expect("no code in backoff", "", 429, "")
		expect("right code in backoff", withCode(totpCode(t, uri, clock)), 429, "")
		if queryInt(t, db, "SELECT COUNT(*) FROM sessions") != sessions {
			t.Fatal("a refused sign-in minted a session")
		}
		clock = clock.Add(30 * time.Second)
		expect("right code after the backoff", withCode(totpCode(t, uri, clock)), 200, "")

		// Wrong codes at the challenge hold a CLI code too. The sign-in throttle
		// is untouched, so the password alone still gets as far as the code.
		for range admission.FailuresBeforeBackoff + 1 {
			if _, err := auth.LoginChallengeTOTP(t.Context(), pending.Challenge.ID, wrong); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatalf("wrong challenge code = %v", err)
			}
		}
		// Here the CLI code crosses the factor budget alone.
		clock = clock.Add(time.Hour)
		pending, err = auth.LocalLogin(t.Context(), "oidc-admin", admin.password, service.ArtifactBrowser)
		if err != nil || pending.Challenge == nil {
			t.Fatalf("login challenge: %v", err)
		}
		crossed = queryInt(t, db, crossings)
		expect("right code clears both budgets", withCode(totpCode(t, uri, clock)), 200, "")
		for range admission.FailuresBeforeBackoff {
			if _, err := auth.LoginChallengeTOTP(t.Context(), pending.Challenge.ID, wrong); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatalf("wrong challenge code = %v", err)
			}
		}
		expect("the code that crosses", withCode(wrong), 401, "bad-second-factor")
		if n := queryInt(t, db, crossings) - crossed; n != 1 {
			t.Fatalf("a code over the factor threshold alone left %d crossing events, want 1", n)
		}
		expect("no code while the factor is held", "", 400, "second-factor-required")
		expect("right code while the factor is held", withCode(totpCode(t, uri, clock)), 429, "")

		// A code beside a wrong password is not looked at: it charges no factor
		// budget, and while the factor is held the answer stays a wrong password's.
		if status, _ := login("incorrect password", withCode(wrong)); status != 401 {
			t.Fatalf("wrong password while the factor is held = %d, want 401", status)
		}
		clock = clock.Add(time.Hour)
		if _, err := auth.LocalLogin(t.Context(), "oidc-admin", admin.password, service.ArtifactBrowser); err != nil {
			t.Fatal(err)
		}
		for range admission.FailuresBeforeBackoff + 1 {
			if status, _ := login("incorrect password", withCode(wrong)); status != 401 {
				t.Fatalf("wrong password with a wrong code = %d, want 401", status)
			}
		}
		if auth.Admission.AccountInBackoff(t.Context(), queryStrings(t, db, "SELECT id FROM accounts WHERE username = 'oidc-admin'")) {
			t.Fatal("a wrong password let a stranger hold the account's factor")
		}
		clock = clock.Add(time.Hour)

		// A seed the server cannot open is its own fault, not a wrong code.
		clock = clock.Add(30 * time.Second)
		blob := "X'00'"
		if db.Engine() == store.EnginePostgres {
			blob = `'\x00'::bytea`
		}
		execRaw(t, db, "UPDATE totp_credentials SET seed = "+blob)
		expect("unreadable seed", withCode(totpCode(t, uri, clock)), 401, "second-factor-unreadable")
	})
}

// With both factors enrolled the code is enough, and two sign-ins with one code at
// the same time mint one session.
func TestCLILocalPasswordCodeBesideAPasskeyIsSingleUse(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		admin := bootstrapWebAuthnAdmin(t, db)
		auth := admin.auth
		clock := time.Now().UTC()
		auth.Now = func() time.Time { return clock }
		uri, err := auth.EnrolTOTPStart(t.Context(), admin.token, waPassword)
		if err != nil {
			t.Fatal(err)
		}
		confirmed, err := auth.EnrolTOTPConfirm(t.Context(), admin.token, totpCode(t, uri, clock))
		if err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(30 * time.Second)
		enrolPasskeyWithCode(t, auth, t.Context(), confirmed.SessionToken, totpCode(t, uri, clock), webauthntest.New(waRPID, waOrigin))
		clock = clock.Add(30 * time.Second)
		code := totpCode(t, uri, clock)
		results := make(chan error, 2)
		for range 2 {
			go func() {
				out, err := auth.LocalLoginWithCode(t.Context(), waAdmin, waPassword, service.ArtifactCLI, code)
				if err == nil && !slices.Equal(out.Assurance.Factors, []string{"password", "totp"}) {
					err = errors.New("wrong assurance")
				}
				results <- err
			}()
		}
		first, second := <-results, <-results
		if (first == nil) == (second == nil) {
			t.Fatalf("two sign-ins with one code = %v and %v, want exactly one session", first, second)
		}
		if n := loginFailures(t, db, "second-factor-replayed"); n != 1 {
			t.Fatalf("%d replay rows, want 1", n)
		}
	})
}

// An authenticator replaced between the check of the code and the sign-in's write
// refuses it, and does not call the code used.
func TestCLILocalPasswordCodeOfAReplacedAuthenticator(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		admin := oidcAdmin(t, db)
		auth := admin.auth
		clock := time.Now().UTC()
		auth.Now = func() time.Time { return clock }
		uri, err := auth.EnrolTOTPStart(t.Context(), admin.token, admin.password)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := auth.EnrolTOTPConfirm(t.Context(), admin.token, totpCode(t, uri, clock)); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(30 * time.Second)
		// The code is checked against the clock after the factor was read and before
		// the write: the factor row changes there, once.
		var replaced sync.Once
		auth.Now = func() time.Time {
			replaced.Do(func() { execRaw(t, db, "UPDATE totp_credentials SET row_version = row_version + 1") })
			return clock
		}
		if _, err := auth.LocalLoginWithCode(t.Context(), "oidc-admin", admin.password, service.ArtifactCLI, totpCode(t, uri, clock)); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("code of a replaced authenticator = %v, want ErrUnauthenticated", err)
		}
		if n := loginFailures(t, db, "second-factor-changed"); n != 1 {
			t.Fatalf("%d rows say that the authenticator changed, want 1", n)
		}
	})
}

// A crossing is reported once per budget, so it is recorded even when the refusal
// that belongs to it cannot be written.
func TestCLILocalPasswordCrossingSurvivesALostRefusal(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		admin := oidcAdmin(t, db)
		auth := admin.auth
		clock := time.Now().UTC()
		auth.Now = func() time.Time { return clock }
		limiter, err := admission.New(admission.Config{ArgonMemoryKiB: crypto.PasswordFloor.MemoryKiB, PerIPPerMinute: 1000, Now: func() time.Time { return clock }})
		if err != nil {
			t.Fatal(err)
		}
		auth.Admission = limiter
		uri, err := auth.EnrolTOTPStart(t.Context(), admin.token, admin.password)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := auth.EnrolTOTPConfirm(t.Context(), admin.token, totpCode(t, uri, clock)); err != nil {
			t.Fatal(err)
		}
		wrong := totpCode(t, uri, clock.Add(-10*time.Minute))
		pending, err := auth.LocalLogin(t.Context(), "oidc-admin", admin.password, service.ArtifactBrowser)
		if err != nil || pending.Challenge == nil {
			t.Fatalf("login challenge: %v", err)
		}
		for range admission.FailuresBeforeBackoff {
			if _, err := auth.LoginChallengeTOTP(t.Context(), pending.Challenge.ID, wrong); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatalf("wrong challenge code = %v", err)
			}
		}
		// The client goes away while its code is checked, before the refusal is written.
		ctx, leave := context.WithCancel(t.Context())
		defer leave()
		auth.Now = func() time.Time { leave(); return clock }
		if _, err := auth.LocalLoginWithCode(ctx, "oidc-admin", admin.password, service.ArtifactCLI, wrong); err == nil || errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("sign-in of a client that left = %v, want its own failure", err)
		}
		if n := loginFailures(t, db, "bad-second-factor"); n != 0 {
			t.Fatalf("the refusal was written %d times, so this proves nothing", n)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type='auth.throttle_crossed'"); n != 1 {
			t.Fatalf("%d crossing events, want 1", n)
		}
	})
}
