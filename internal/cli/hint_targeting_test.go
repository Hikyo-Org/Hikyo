package cli_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/cli"
)

// The next-step commands of pki and scim repeat the caller's targeting flags.
func TestPKIAndSCIMHintsKeepTargeting(t *testing.T) {
	scope := []string{"--instance", "local", "--org", "org_70"}
	for _, tc := range []struct {
		args []string
		body string
		want string
	}{
		{
			args: []string{"pki", "issuer", "create-intermediate", "edge", "--common-name", "Edge"},
			body: `{"name":"edge","csr_pem":"CSR"}`,
			want: "hikyo pki issuer install edge --instance local --org org_70",
		},
		{
			args: []string{"scim", "binding", "create", "--provider", "corp", "--kind", "oidc"},
			body: `{"id":"scb_1"}`,
			want: "hikyo scim credential mint scb_1 --instance local --org org_70",
		},
	} {
		ios, stdout, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(tc.body))
		}))
		if code := cli.Run(t.Context(), ios, append(append([]string{}, tc.args...), scope...)); code != cli.ExitOK {
			t.Fatalf("%v: exit %d: %s", tc.args, code, stderr)
		}
		if out := stdout.String() + stderr.String(); !strings.Contains(out, tc.want) {
			t.Errorf("%v: output lacks %q:\n%s", tc.args, tc.want, out)
		}
	}
}
