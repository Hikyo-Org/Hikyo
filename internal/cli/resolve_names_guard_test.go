package cli_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/cli"
)

// guardRow is one verb run with name pins. The fake server fails the test when a
// request addresses an org, project, environment or key by name, in the path, the
// query or a JSON body, so a verb added later that forgets to arm resolution fails
// here. Every row must also reach the server and exit as stated.
type guardRow struct {
	args  []string
	pin   string // the .hikyo.json; the full org/project/env pin when empty
	stdin string
	code  int // 0 is cli.ExitOK
	// reach requires the verb's own (non-list) request, which the fake records.
	reach bool
}

const (
	fullPin    = `{"org":"acme","project":"shop","env":"development"}`
	projectPin = `{"org":"acme","project":"shop"}`
	orgPin     = `{"org":"acme"}`
)

func TestEveryListedTenantScopedVerbAddressesObjectsByID(t *testing.T) {
	// Not covered, with the reason: `run` and `compose` (workload credentials take
	// IDs only, see TestMachineTargetRefusesNamesWithIDsRequired), `values import`
	// and `import` (need source files and a terminal), `access member invite`,
	// `access invitation accept`, `machine reveal`, `lease mint`, `sa credential
	// mint` and `scim credential mint` (display-once secrets need a terminal or a
	// print destination), `dev session` mint (terminal and fresh reauthentication),
	// `cert issue` (needs a CSR file), the transit data verbs (input files) and
	// `project settings`, `sa binding` and `dynamic-provider credential` (no read
	// route the fake models without a provider object). The table therefore covers
	// the listed verbs, not every verb.
	for _, row := range []guardRow{
		{args: []string{"values", "list"}},
		{args: []string{"values", "get", "API_HOST"}},
		{args: []string{"values", "set", "API_HOST", "--stdin"}, stdin: "x\n", reach: true},
		{args: []string{"values", "diff", "--left", "development", "--right", "production"}},
		{args: []string{"values", "copy", "--from", "development", "--to", "staging", "--keys", "API_HOST"}, reach: true},
		{args: []string{"values", "publish", "--versions", "ver_1"}, reach: true},
		{args: []string{"key", "list"}},
		{args: []string{"key", "show", "API_HOST"}, reach: true},
		{args: []string{"key", "create", "--name", "LOG_LEVEL", "--classification", "config", "--declaration", `{"rule":{"type":"string"}}`, "--required-in", "development"}, reach: true},
		{args: []string{"key", "update", "API_HOST", "--deprecated"}, reach: true},
		{args: []string{"key", "group", "list"}},
		{args: []string{"key", "group", "create", "--name", "g"}, reach: true},
		{args: []string{"folder", "list"}},
		{args: []string{"folder", "create", "--path", "a"}, reach: true},
		{args: []string{"env", "list"}},
		{args: []string{"env", "show", "development"}},
		{args: []string{"env", "create", "--name", "qa"}, reach: true},
		{args: []string{"project", "list"}},
		{args: []string{"project", "show", "shop"}},
		{args: []string{"org", "show", "acme"}},
		{args: []string{"project", "capacity", "get"}, reach: true},
		{args: []string{"access", "grant", "list"}, pin: projectPin},
		{args: []string{"access", "grant", "add", "--principal", "usr_1", "--capability", "read"}, pin: projectPin, reach: true},
		{args: []string{"access", "member", "list"}, pin: projectPin},
		{args: []string{"access", "rule", "list"}},
		{args: []string{"access", "rule", "add", "--principal", "usr_1", "--capability", "read", "--only-env", "development"}, reach: true},
		{args: []string{"access", "who-can", "--permission", "read", "--key", "API_HOST"}, reach: true},
		{args: []string{"access", "policy", "list"}},
		{args: []string{"access", "policy", "create", "--capability", "read", "--approver", "principal:usr_1", "--covers", "development"}, reach: true},
		{args: []string{"access", "request", "list"}},
		{args: []string{"access", "request", "create", "--capability", "read", "--duration", "1h", "--reason", "r"}, reach: true},
		{args: []string{"access", "invitation", "list"}, pin: orgPin},
		{args: []string{"access", "registration", "show"}, pin: orgPin},
		{args: []string{"approval", "policy", "list"}},
		{args: []string{"approval", "policy", "create", "--approver", "principal:usr_1", "--covers", "development"}, reach: true},
		{args: []string{"approval", "request", "list"}},
		{args: []string{"audit", "query"}},
		{args: []string{"rotation", "list"}},
		{args: []string{"ssh-ca", "list"}},
		{args: []string{"env", "param", "list"}},
		{args: []string{"env", "param", "add", "--name", "NAME", "--pattern", ".*"}, reach: true},
		{args: []string{"adapter", "list"}},
		{args: []string{"adapter", "credential", "revoke", "--adapter", "adp_1"}, reach: true},
		{args: []string{"file-target", "list"}},
		{args: []string{"dynamic-provider", "list"}},
		{args: []string{"lease", "list"}},
		{args: []string{"sa", "list"}},
		{args: []string{"sa", "credential", "list", "--sa", "sa_1"}},
		{args: []string{"scim", "binding", "list"}},
		{args: []string{"scim", "mapping", "list", "bnd_1"}},
		{args: []string{"scim", "mapping", "add", "bnd_1", "--group", "scg_finance", "--template", "t", "--project", "shop", "--env", "development"}, reach: true},
		{args: []string{"scim", "credential", "list", "bnd_1"}},
		{args: []string{"pki", "profile", "list"}},
		{args: []string{"pki", "profile", "bind", "pfl_1", "--env", "development"}, reach: true},
		{args: []string{"cert", "list"}},
		{args: []string{"revision", "list"}},
		{args: []string{"pin", "list"}},
		{args: []string{"pin", "create", "--workload", "wl_1", "--revision", "1"}, reach: true},
		{args: []string{"personal", "list"}},
		{args: []string{"personal", "set", "API_HOST", "--stdin"}, stdin: "x\n", reach: true},
		{args: []string{"org", "retention", "get"}},
		{args: []string{"project", "retention", "get"}},
		{args: []string{"transit", "key", "list"}},
		{args: []string{"reencrypt"}, reach: true},
		{args: []string{"incident", "open", "--scope", "project"}, reach: true},
		{args: []string{"dev", "session", "list"}},
	} {
		t.Run(strings.Join(row.args, "_"), func(t *testing.T) {
			server := newNameServer(t) // fails the test on any name where an ID belongs
			ios, _, stderr := definitionsTestIO(t, server)
			if row.stdin != "" {
				ios.Stdin = strings.NewReader(row.stdin)
			}
			pin := row.pin
			if pin == "" {
				pin = fullPin
			}
			writePin(t, ios.Workdir, pin)
			code := cli.Run(t.Context(), ios, append(append([]string{}, row.args...), "--instance", "local"))
			if code != row.code {
				t.Errorf("exit=%d, want %d: %s", code, row.code, stderr)
			}
			if server.served == 0 {
				t.Errorf("the verb never reached the server, so it proved nothing: %s", stderr)
			}
			if row.reach && len(server.requests) == 0 {
				t.Errorf("the verb never made its own request: %s", stderr)
			}
		})
	}
}

func TestRequestOracleChecksKeyResourceSegments(t *testing.T) {
	const base = "/api/v1/orgs/" + nameOrgID + "/projects/" + nameProjID
	for _, tc := range []struct {
		method, path string
		raw          bool
	}{
		{http.MethodGet, base + "/keys/API_HOST", true},
		{http.MethodGet, base + "/keys/" + nameKeyID, false},
		{http.MethodGet, base + "/keys", false},
		{http.MethodGet, base + "/keys/order", true}, // only environments have a reorder route
		{http.MethodPut, base + "/keys/order", true},
		{http.MethodPut, base + "/environments/order", false}, // the reorder route
		{http.MethodGet, base + "/environments/order", true},  // `order` is also an environment name
		{http.MethodPatch, base + "/environments/order", true},
		{http.MethodGet, base + "/environments/" + nameDevID + "/transit-keys/payments", false}, // a transit key is addressed by name
	} {
		r, _ := http.NewRequestWithContext(t.Context(), tc.method, "https://x"+tc.path, nil)
		if got := rawName(r, nil) != ""; got != tc.raw {
			t.Errorf("rawName(%s %s) flagged=%v, want %v", tc.method, tc.path, got, tc.raw)
		}
	}
}
