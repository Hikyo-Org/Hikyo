package cli

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

var (
	wireCode = map[int]string{401: "unauthenticated", 403: "forbidden", 404: "not_found", 500: "internal"}
	wantExit = map[int]int{401: ExitAuth, 403: ExitRefused, 404: ExitNotFound, 500: ExitInternal}
)

const (
	scopeOrg     = "org_11111111-1111-4111-8111-111111111111"
	scopeProject = "prj_22222222-2222-4222-8222-222222222222"
	scopeEnv     = "env_33333333-3333-4333-8333-333333333333"
)

func TestScopeFlags(t *testing.T) {
	const prefix = "/api/v1"
	org, prj, env := " --org "+scopeOrg, " --project "+scopeProject, " --env "+scopeEnv
	for _, tc := range []struct{ name, path, want string }{
		{"environment value route", prefix + "/orgs/" + scopeOrg + "/projects/" + scopeProject + "/environments/" + scopeEnv + "/values", org + prj + env},
		{"environment delivery route", prefix + "/orgs/" + scopeOrg + "/projects/" + scopeProject + "/environments/" + scopeEnv + "/delivery", org + prj + env},
		{"environment clone action", prefix + "/orgs/" + scopeOrg + "/projects/" + scopeProject + "/environments/clone", org + prj},
		{"project route", prefix + "/orgs/" + scopeOrg + "/projects/" + scopeProject + "/definitions/export?x=1", org + prj},
		{"org route", prefix + "/orgs/" + scopeOrg + "/projects", org},
		{"names are not immutable ids", prefix + "/orgs/acme/projects/web/environments/prod", ""},
		{"project action", prefix + "/orgs/" + scopeOrg + "/projects/reorder", org},
		{"non-UUID suffix", prefix + "/orgs/org_a", ""},
		{"wrong prefix for the slot", prefix + "/orgs/" + scopeProject, ""},
		{"environment without project", prefix + "/orgs/" + scopeOrg + "/environments/" + scopeEnv, org},
		{"unrelated route", prefix + "/auth/whoami", ""},
		{"no scope", "/", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := scopeFlags(tc.path); got != tc.want {
				t.Fatalf("scopeFlags(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestAuthHints(t *testing.T) {
	artifact := func(kind crypto.ArtifactType) string {
		v, _, err := crypto.NewArtifact(kind)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	human := artifact(crypto.ArtifactCLISession)
	withheld, passkey, enrolling := "instance-step-up", true, true
	for _, tc := range []struct {
		name        string
		bearer      string
		machine     bool
		status      int
		path        string
		who         *apigen.WhoAmI // nil: the probe answers probeStatus
		probeStatus int
		want        string // "" means no hint
		probes      int
	}{
		{"step-up on 403", human, false, 403, "/api/v1/instance/audit", &apigen.WhoAmI{InstanceAuthorityWithheld: &withheld}, 0, "hikyo account factor step-up --instance test`", 1},
		{"step-up on 404 with passkey", human, false, 404, "/api/v1/orgs/o", &apigen.WhoAmI{InstanceAuthorityWithheld: &withheld, InstanceStepUpPasskey: &passkey}, 0, "sign in again with a passkey: `hikyo login {origin} --name test`", 1},
		{"enrolment gate on 403", human, false, 403, "/api/v1/orgs", &apigen.WhoAmI{EnrolmentRequired: &enrolling}, 0, "`hikyo account factor enrol-totp --instance test`, then `hikyo account factor confirm-totp --instance test`, then `hikyo account factor step-up --instance test`", 1},
		{"enrolment gate on a legacy 404", human, false, 404, "/api/v1/orgs", &apigen.WhoAmI{EnrolmentRequired: &enrolling}, 0, "hikyo account factor enrol-totp", 1},
		{"403 without withheld authority", human, false, 403, "/api/v1/orgs/o", &apigen.WhoAmI{}, 0, "", 1},
		{"failing probe keeps the error bare", human, false, 403, "/api/v1/orgs/o", nil, 500, "", 1},
		{"audit 404", human, false, 404, "/api/v1/orgs/o/audit", &apigen.WhoAmI{}, 0, "audit-read", 1},
		{"machine audit 404", "machine", true, 404, "/api/v1/orgs/o/audit", nil, 0, "credential lacks audit read", 0},
		{"developer 401 carries the request scope", artifact(crypto.ArtifactDeveloperCredential), false, 401, "/api/v1/orgs/" + scopeOrg + "/projects/" + scopeProject + "/environments/" + scopeEnv + "/values", nil, 0, "`hikyo dev session --instance test --org " + scopeOrg + " --project " + scopeProject + " --env " + scopeEnv + "`", 0},
		{"human 401 with ended session", human, false, 401, "/api/v1/orgs", nil, 401, "hikyo login {origin} --name test`", 1},
		{"uniform 401 on a live session", human, false, 401, "/api/v1/orgs", &apigen.WhoAmI{}, 0, "", 1},
		{"human 401 with failing probe", human, false, 401, "/api/v1/orgs", nil, 500, "", 1},
		{"machine 401", "machine", true, 401, "/api/v1/orgs", nil, 0, "hikyo sa credential mint --sa <id> --instance test`", 0},
		{"machine 403 is never probed", "machine", true, 403, "/api/v1/orgs", &apigen.WhoAmI{InstanceAuthorityWithheld: &withheld}, 0, "", 0},
		{"developer 401", artifact(crypto.ArtifactDeveloperCredential), false, 401, "/api/v1/orgs", nil, 0, "`hikyo dev session revoke --id <id> --instance test`, then `hikyo dev session --instance test`", 0},
		{"developer 403 is never probed", artifact(crypto.ArtifactDeveloperCredential), false, 403, "/api/v1/orgs", &apigen.WhoAmI{InstanceAuthorityWithheld: &withheld}, 0, "", 0},
		{"500 gets nothing", human, false, 500, "/api/v1/orgs", nil, 0, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probes := 0
			srv := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == api.PathPrefix+"/auth/whoami" {
					probes++
					if tc.who == nil {
						w.WriteHeader(tc.probeStatus)
						_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":"probe"}}`, wireCode[tc.probeStatus])
						return
					}
					_ = jsonwire.Encode(w, tc.who)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":"original refusal"}}`, wireCode[tc.status])
			}))
			defer srv.Close()
			client, err := NewClient(pinnedTestEntry("test", srv), tc.bearer)
			if err != nil {
				t.Fatal(err)
			}
			client.machine = tc.machine
			err = client.Do(t.Context(), http.MethodGet, tc.path, nil, nil)
			if err == nil {
				t.Fatalf("err=%v", err)
			}
			msg := err.Error()
			want := strings.ReplaceAll(tc.want, "{origin}", client.Entry.Origin)
			if want == "" && strings.Contains(msg, "hint:") || want != "" && !strings.Contains(msg, want) {
				t.Fatalf("message %q, want hint %q", msg, want)
			}
			if tc.status < 500 && !strings.HasPrefix(msg, "original refusal") {
				t.Fatalf("original message not first: %q", msg)
			}
			var ce *Error
			if !errors.As(err, &ce) || ce.Code != wantExit[tc.status] {
				t.Fatalf("exit code %v, want %d", ce, wantExit[tc.status])
			}
			if probes != tc.probes {
				t.Fatalf("probes=%d, want %d", probes, tc.probes)
			}
		})
	}
}

// A caller that names TOTP step-up itself drops only that hint: an ended
// session or a passkey account must still get its own recovery step.
func TestNoTOTPStepUpHintKeepsOtherHints(t *testing.T) {
	human, _, err := crypto.NewArtifact(crypto.ArtifactCLISession)
	if err != nil {
		t.Fatal(err)
	}
	withheld, passkey := "instance-step-up", true
	for _, tc := range []struct {
		name     string
		status   int
		who      *apigen.WhoAmI // nil: whoami answers 401
		wantHint string         // "" means no hint
	}{
		{"ended session keeps the login hint", 401, nil, "hikyo login {origin} --name test`"},
		{"TOTP step-up hint is dropped", 403, &apigen.WhoAmI{InstanceAuthorityWithheld: &withheld}, ""},
		{"passkey step-up hint is kept", 403, &apigen.WhoAmI{InstanceAuthorityWithheld: &withheld, InstanceStepUpPasskey: &passkey}, "sign in again with a passkey: `hikyo login {origin} --name test`"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == api.PathPrefix+"/auth/whoami" && tc.who != nil {
					_ = jsonwire.Encode(w, tc.who)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":"original refusal"}}`, wireCode[tc.status])
			}))
			defer srv.Close()
			client, err := NewClient(pinnedTestEntry("test", srv), human)
			if err != nil {
				t.Fatal(err)
			}
			client.noTOTPStepUpHint = true
			msg := client.Do(t.Context(), http.MethodPost, "/api/v1/orgs", nil, nil).Error()
			want := strings.ReplaceAll(tc.wantHint, "{origin}", client.Entry.Origin)
			if want == "" && strings.Contains(msg, "hint:") || want != "" && !strings.Contains(msg, want) {
				t.Fatalf("message %q, want hint %q", msg, want)
			}
		})
	}
}

func TestLoginCommandQuotesOrigin(t *testing.T) {
	c := &Client{Entry: TrustEntry{Name: "prod", Origin: "https://[::1]:8443"}}
	if got, want := c.loginCommand(), onPlatform("hikyo login 'https://[::1]:8443' --name prod", `hikyo login "https://[::1]:8443" --name prod`); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
