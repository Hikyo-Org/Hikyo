package cli

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

func TestAuthHints(t *testing.T) {
	artifact := func(kind crypto.ArtifactType) string {
		v, _, err := crypto.NewArtifact(kind)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	human := artifact(crypto.ArtifactCLISession)
	withheld, passkey := "instance-step-up", true
	for _, tc := range []struct {
		name    string
		bearer  string
		machine bool
		status  int
		path    string
		who     *apigen.WhoAmI // nil: the probe fails
		want    string         // "" means no hint
		probes  int
	}{
		{"step-up on 403", human, false, 403, "/api/v1/instance/audit", &apigen.WhoAmI{InstanceAuthorityWithheld: &withheld}, "hikyo account factor step-up", 1},
		{"step-up on 404 with passkey", human, false, 404, "/api/v1/orgs/o", &apigen.WhoAmI{InstanceAuthorityWithheld: &withheld, InstanceStepUpPasskey: &passkey}, "use a passkey", 1},
		{"403 without withheld authority", human, false, 403, "/api/v1/orgs/o", &apigen.WhoAmI{}, "", 1},
		{"failing probe keeps the error bare", human, false, 403, "/api/v1/orgs/o", nil, "", 1},
		{"audit 404", human, false, 404, "/api/v1/orgs/o/audit", &apigen.WhoAmI{}, "audit-read", 1},
		{"human 401", human, false, 401, "/api/v1/orgs", nil, "hikyo login", 0},
		{"machine 401", "machine", true, 401, "/api/v1/orgs", nil, "hikyo sa credential mint", 0},
		{"machine 403 is never probed", "machine", true, 403, "/api/v1/orgs", &apigen.WhoAmI{InstanceAuthorityWithheld: &withheld}, "", 0},
		{"developer 401", artifact(crypto.ArtifactDeveloperCredential), false, 401, "/api/v1/orgs", nil, "hikyo dev session revoke", 0},
		{"500 gets nothing", human, false, 500, "/api/v1/orgs", nil, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probes := 0
			srv := newRevisionAwareFixtureServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == api.PathPrefix+"/auth/whoami" {
					probes++
					if tc.who == nil {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					_ = jsonwire.Encode(w, tc.who)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"error":{"code":"forbidden","message":"original refusal"}}`))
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
			if tc.want == "" && strings.Contains(msg, "hint:") || tc.want != "" && !strings.Contains(msg, tc.want) {
				t.Fatalf("message %q, want hint %q", msg, tc.want)
			}
			if tc.status == 403 || tc.status == 404 {
				if !strings.Contains(msg, "original refusal") {
					t.Fatalf("original message lost: %q", msg)
				}
			}
			if probes != tc.probes {
				t.Fatalf("probes=%d, want %d", probes, tc.probes)
			}
		})
	}
}
