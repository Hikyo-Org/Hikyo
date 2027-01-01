package cli_test

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/cli"
)

// The notice follows the algorithm the server reports, so a default or a kept
// algorithm is covered, and it stays off stdout. Every command that reports a
// new use of an algorithm has a row.
func TestRetiringAlgorithmNotice(t *testing.T) {
	const at = "2026-12-31T00:00:00Z"
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	policy := file("policy.json", `{"allowed_issuers":["issuing"],"dns_patterns":["a.example.com"],"key_algorithms":["ecdsa-p256"],"key_usages":["digital-signature"],"ext_key_usages":["server-auth"],"max_ttl_seconds":3600}`)
	csr := file("api.csr", "-----BEGIN CERTIFICATE REQUEST-----\nAA==\n-----END CERTIFICATE REQUEST-----\n")
	pub := file("id.pub", "ssh-ed25519 AAAA\n")

	alg := func(a string) string { return fmt.Sprintf(`{"key_algorithm":%q}`, a) }
	leaf := func(a string) string { return `{"certificate":` + alg(a) + `}` }
	pkiProfile := func(a string) string { return `{"policy":{"key_algorithms":[` + a + `]}}` }
	sshProfile := func(a string) string { return `{"key_algorithms":[` + a + `]}` }
	// The active key comes second: the order is by server clock.
	ca := func(active, retiring string) string {
		key := `{"id":"k%d","algorithm":%q,"state":%q,"created_at":"` + at + `"}`
		return `{"keys":[` + fmt.Sprintf(key, 1, retiring, "retiring") + `,` + fmt.Sprintf(key, 2, active, "active") + `]}`
	}
	notice := func(algorithm, replacement string) string {
		return "warning: NIST deprecates " + algorithm + " and disallows new signatures with it after 2027-12-31; prefer " + replacement + "\n"
	}

	env := []string{"--org", "org_70", "--project", "prj_70", "--env", "env_70"}
	in := func(args ...string) []string { return append(args, env...) }
	const inProfile = ", through a profile that allows it"
	for name, tc := range map[string]struct {
		args     []string
		response string
		want     string
	}{
		"issuer create":            {[]string{"pki", "issuer", "create-root", "issuing", "--common-name", "x"}, alg("ecdsa-p256"), notice("ecdsa-p256", "ecdsa-p384")},
		"issuer rotate":            {[]string{"pki", "issuer", "rotate", "issuing"}, alg("ecdsa-p256"), notice("ecdsa-p256", "ecdsa-p384")},
		"issuer rotate on P-384":   {[]string{"pki", "issuer", "rotate", "issuing"}, alg("ecdsa-p384"), ""},
		"PKI profile create":       {[]string{"pki", "profile", "create", "web", "--policy-file", policy}, pkiProfile(`"ecdsa-p256","ecdsa-p384","ed25519"`), notice("ecdsa-p256", "ecdsa-p384") + notice("ed25519", "ecdsa-p384")},
		"PKI profile update":       {[]string{"pki", "profile", "update", "web", "--policy-file", policy}, pkiProfile(`"ecdsa-p256"`), notice("ecdsa-p256", "ecdsa-p384 in a new profile")},
		"PKI profile show":         {[]string{"pki", "profile", "show", "web"}, pkiProfile(`"ecdsa-p256"`), ""},
		"certificate issue":        {in("cert", "issue", "--profile", "web", "--csr-file", csr, "--dns", "a.example.com"), leaf("ecdsa-p256"), notice("ecdsa-p256", "ecdsa-p384"+inProfile)},
		"certificate renew":        {in("cert", "renew", "cert_1"), alg("ecdsa-p256"), notice("ecdsa-p256", "a new certificate on ecdsa-p384"+inProfile)},
		"certificate revoke":       {in("cert", "revoke", "cert_1"), alg("ecdsa-p256"), ""},
		"SSH CA create":            {in("ssh-ca", "create", "ca"), ca("ed25519", "rsa-3072"), notice("ed25519", "rsa-3072")},
		"SSH CA rotate":            {in("ssh-ca", "rotate", "sca_1"), ca("ecdsa-p256", "ed25519"), notice("ecdsa-p256", "rsa-3072")},
		"SSH CA rotate to RSA":     {in("ssh-ca", "rotate", "sca_1"), ca("rsa-3072", "ed25519"), ""},
		"SSH profile create":       {in("ssh-profile", "create", "deploy", "--ca", "sca_1", "--principal", "deploy", "--key-algorithm", "ed25519", "--default-ttl", "1h", "--max-ttl", "8h"), sshProfile(`"ed25519","rsa-3072"`), notice("ed25519", "rsa-3072")},
		"SSH profile update":       {in("ssh-profile", "update", "scp_1", "--max-ttl", "4h"), sshProfile(`"ed25519"`), notice("ed25519", "rsa-3072")},
		"SSH certificate issue":    {in("ssh-cert", "issue", "--profile", "scp_1", "--public-key-file", pub), leaf("ed25519"), notice("ed25519", "rsa-3072"+inProfile)},
		"Transit key create":       {in("transit", "key", "create", "sign", "--algorithm", "ed25519"), `{"algorithm":"ed25519"}`, notice("ed25519", "mldsa65")},
		"Transit key rotate":       {in("transit", "key", "rotate", "sign"), `{"algorithm":"ed25519"}`, notice("ed25519", "a new mldsa65 key")},
		"Transit key on ML-DSA-65": {in("transit", "key", "rotate", "sign"), `{"algorithm":"mldsa65"}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			ios, stdout, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.response)
			}))
			if code := cli.Run(t.Context(), ios, append(tc.args, "--instance", "local")); code != cli.ExitOK {
				t.Fatalf("code=%d stderr=%s", code, stderr)
			}
			var got strings.Builder
			for line := range strings.Lines(stderr.String()) {
				if strings.Contains(line, "NIST") {
					got.WriteString(line)
				}
			}
			if got.String() != tc.want {
				t.Fatalf("notice = %q, want %q", got.String(), tc.want)
			}
			if strings.Contains(stdout.String(), "NIST") {
				t.Fatalf("the notice reached stdout: %s", stdout)
			}
		})
	}
}
