package cli_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/cli"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// A name pin, then a developer credential in custody (keyed by IDs), then run:
// the names resolve through the stored human session before the custody lookup.
func TestNamePinThenRunResolvesThroughHumanSession(t *testing.T) {
	cli.StrictIDShape(t)
	var paths []string
	ios, _, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/me/orgs":
			_, _ = w.Write([]byte(`{"count":1,"items":[{"id":"` + developerOrg + `","name":"acme"}]}`))
		case strings.HasSuffix(r.URL.Path, "/projects"):
			_, _ = w.Write([]byte(`{"count":1,"items":[{"id":"` + developerProject + `","name":"shop","created_at":"2026-01-01T00:00:00Z"}]}`))
		case strings.HasSuffix(r.URL.Path, "/environments"):
			_, _ = w.Write([]byte(`{"count":1,"items":[{"id":"` + developerEnv + `","name":"development","display_order":1,"created_at":"2026-01-01T00:00:00Z"}]}`))
		case strings.HasSuffix(r.URL.Path, "/delivery"):
			_ = jsonwire.Encode(w, apigen.DeliveryResponse{CredentialId: developerID, Revision: 1, SchemaRevision: 1, Keys: []apigen.DeliveredKey{}})
		default:
			t.Errorf("unexpected call %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	putDeveloperCredential(t, ios, developerID, time.Now().Add(time.Hour))
	if err := os.WriteFile(filepath.Join(ios.Workdir, cli.PinFileName), []byte(`{"org":"acme","project":"shop","env":"development"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	execs := 0
	ios.Exec = func(string, []string, []string) error { execs++; return nil }
	if code := cli.Run(t.Context(), ios, []string{"run", "--instance", "local", "--", "true"}); code != cli.ExitOK || execs != 1 {
		t.Fatalf("code=%d execs=%d stderr=%s", code, execs, stderr)
	}
	if !strings.Contains(stderr.String(), `resolved names: env "development" is `+developerEnv) {
		t.Fatalf("resolution not shown: %s", stderr)
	}
}

// An environment whose NAME starts with an ID prefix resolves like any name, so
// `dev session` and `run` look custody up under the same real ID.
func TestEnvironmentNamedLikeAnIDAgreesBetweenDevSessionAndRun(t *testing.T) {
	cli.StrictIDShape(t)
	handler := func(paths *[]string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*paths = append(*paths, r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(r.URL.Path, "/environments"):
				_, _ = w.Write([]byte(`{"count":1,"items":[{"id":"` + developerEnv + `","name":"env_staging","display_order":1,"created_at":"2026-01-01T00:00:00Z"}]}`))
			case strings.HasSuffix(r.URL.Path, "/delivery"):
				_ = jsonwire.Encode(w, apigen.DeliveryResponse{CredentialId: developerID, Revision: 1, SchemaRevision: 1, Keys: []apigen.DeliveredKey{}})
			default:
				http.NotFound(w, r)
			}
		})
	}
	var mintPaths, runPaths []string
	ios, _, stderr := definitionsTestIO(t, handler(&mintPaths))
	ios.TerminalSession, _ = terminalSession(t, "y\n")
	cli.Run(t.Context(), ios, []string{"dev", "session", "--instance", "local", "--org", developerOrg, "--project", developerProject, "--env", "env_staging"})
	want := "/api/v1/orgs/" + developerOrg + "/projects/" + developerProject + "/environments/" + developerEnv + "/revisions/latest"
	if len(mintPaths) < 2 || mintPaths[len(mintPaths)-1] != want {
		t.Fatalf("dev session did not use the resolved ID: %v stderr=%s", mintPaths, stderr)
	}
	ios, _, stderr = definitionsTestIO(t, handler(&runPaths))
	putDeveloperCredential(t, ios, developerID, time.Now().Add(time.Hour))
	execs := 0
	ios.Exec = func(string, []string, []string) error { execs++; return nil }
	args := []string{"run", "--instance", "local", "--org", developerOrg, "--project", developerProject, "--env", "env_staging", "--", "true"}
	if code := cli.Run(t.Context(), ios, args); code != cli.ExitOK || execs != 1 {
		t.Fatalf("run did not find custody under the resolved ID: code=%d execs=%d stderr=%s", code, execs, stderr)
	}
}

func TestNamePinThenRunWithoutHumanSessionRefuses(t *testing.T) {
	cli.StrictIDShape(t)
	ios, _, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a refused name reached %s", r.URL.Path)
		http.NotFound(w, r)
	}))
	putDeveloperCredential(t, ios, developerID, time.Now().Add(time.Hour))
	st, err := cli.NewState(ios.Env)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteSession("local"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ios.Workdir, cli.PinFileName), []byte(`{"org":"acme","project":"shop","env":"development"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code := cli.Run(t.Context(), ios, []string{"run", "--instance", "local", "--", "true"})
	if code != cli.ExitAuth || !strings.Contains(stderr.String(), "hikyo login") || !strings.Contains(stderr.String(), "pin the IDs") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
}

// A pin must never affect a verb that does not address it.
func TestStalePinDoesNotBlockVerbsThatDoNotUseIt(t *testing.T) {
	for _, tc := range []struct {
		name, pin string
		args      []string
		want      string
	}{
		{"instance verb", `{"org":"ghost"}`, []string{"rotate-token-key", "--yes"}, "POST /api/v1/instance/rotate-token-key"},
		{"env create", `{"org":"acme","project":"shop","env":"ghost"}`, []string{"env", "create", "--name", "qa"}, "POST " + nameBase + "/environments"},
		{"env list", `{"org":"acme","project":"shop","env":"ghost"}`, []string{"env", "list"}, ""},
		{"project list", `{"org":"acme","project":"ghost"}`, []string{"project", "list"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newNameServer(t)
			ios, _, stderr := definitionsTestIO(t, server)
			if err := os.WriteFile(filepath.Join(ios.Workdir, cli.PinFileName), []byte(tc.pin), 0o600); err != nil {
				t.Fatal(err)
			}
			code := cli.Run(t.Context(), ios, append(tc.args, "--instance", "local"))
			if strings.Contains(stderr.String(), "matches no") {
				t.Fatalf("a pin below the verb's depth was resolved: %s", stderr)
			}
			if tc.want != "" {
				server.saw(t, tc.want)
			} else if code != cli.ExitOK {
				t.Fatalf("code=%d stderr=%s", code, stderr)
			}
		})
	}
}

func TestOrgNamesResolveThroughOwnOrgsNotTheOperatorList(t *testing.T) {
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "values", "diff", "--org", "acme", "--project", "shop", "--left", "development", "--right", "production")
	if code != cli.ExitOK || server.lists["operator-orgs"] != 0 {
		t.Fatalf("code=%d operator list calls=%d stderr=%s", code, server.lists["operator-orgs"], stderr)
	}
	for _, want := range []string{`resolved names: org "acme" is `, `resolved names: env "development" is `, `resolved names: env "production" is `} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("missing %q in %s", want, stderr)
		}
	}
	code, stderr = runNamed(t, newNameServer(t), "project", "list", "--org", "nope")
	if code != cli.ExitNotFound || !strings.Contains(stderr, "pass the org ID") || !strings.Contains(stderr, `"acme" (`+nameOrgID+`)`) {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
}

func TestEnvironmentFlagsOfKeyEnvAndPolicyVerbsAcceptNames(t *testing.T) {
	server := newNameServer(t)
	for _, args := range [][]string{
		{"key", "create", "--name", "LOG_LEVEL", "--classification", "config", "--declaration", `{"rule":{"type":"string"}}`,
			"--required-in", "development,production", "--forbidden-in", "staging", "--personal-required-in", "development"},
		{"env", "reorder", "production,development,staging"},
		{"access", "policy", "create", "--capability", "read", "--approver", "principal:usr_1", "--covers", "production"},
		{"approval", "policy", "create", "--approver", "principal:usr_1", "--covers", "production"},
	} {
		if code, stderr := runNamed(t, server, append(args, "--org", "acme", "--project", "shop")...); code != cli.ExitOK {
			t.Fatalf("%v: code=%d stderr=%s", args, code, stderr)
		}
	}
	server.saw(t, `"environment_ids":["`+nameDevID+`","`+nameProdID+`"]`)
	server.saw(t, `"environment_ids":["`+nameProdID+`","`+nameDevID+`","`+nameStageID+`"]`)
	server.saw(t, "/access-policies")
	server.saw(t, `"environment_id":"`+nameProdID+`"`)
}

func TestConfirmProtectedStaysIDOnly(t *testing.T) {
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "values", "publish", "--versions", "ver_1", "--confirm-protected", "env_staging", "--org", "acme", "--project", "shop", "--env", "development")
	if code != cli.ExitUsage || !strings.Contains(stderr, "takes environment IDs") || len(server.requests) != 0 {
		t.Fatalf("code=%d stderr=%s requests=%q", code, stderr, server.requests)
	}
}

func TestProjectCapacityVerbsResolveTheProjectName(t *testing.T) {
	server := newNameServer(t)
	runNamed(t, server, "project", "capacity", "get", "--org", "acme", "--project", "shop")
	server.saw(t, "GET "+nameBase+"/capacity")
}

func TestStaleEnvironmentDoesNotBlockProjectLevelVerbs(t *testing.T) {
	for _, args := range [][]string{{"folder", "list"}, {"key", "list"}} {
		server := newNameServer(t)
		code, stderr := runNamed(t, server, append(args, "--org", "acme", "--project", "shop", "--env", "ghost")...)
		if code != cli.ExitOK || strings.Contains(stderr, "matches no") {
			t.Fatalf("%v: code=%d stderr=%s", args, code, stderr)
		}
	}
	// A verb that does address the environment still refuses the stale name.
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "values", "list", "--org", "acme", "--project", "shop", "--env", "ghost")
	if code != cli.ExitNotFound || !strings.Contains(stderr, `env "ghost" matches no env`) {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
}

// A name pin and a config ID for the same environment agree; different targets
// stay a conflict.
func TestNamePinAgainstComposeConfigComparesAfterResolution(t *testing.T) {
	cli.StrictIDShape(t)
	for _, tc := range []struct {
		pinEnv string
		ok     bool
	}{{"development", true}, {"staging", false}} {
		ios, _, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/api/v1/me/orgs":
				_, _ = w.Write([]byte(`{"count":1,"items":[{"id":"` + developerOrg + `","name":"acme"}]}`))
			case strings.HasSuffix(r.URL.Path, "/projects"):
				_, _ = w.Write([]byte(`{"count":1,"items":[{"id":"` + developerProject + `","name":"shop","created_at":"2026-01-01T00:00:00Z"}]}`))
			case strings.HasSuffix(r.URL.Path, "/environments"):
				_, _ = w.Write([]byte(`{"count":2,"items":[{"id":"` + developerEnv + `","name":"development","display_order":1,"created_at":"2026-01-01T00:00:00Z"},{"id":"env_01989abc-def0-7123-8123-0000000000ff","name":"staging","display_order":2,"created_at":"2026-01-01T00:00:00Z"}]}`))
			case strings.HasSuffix(r.URL.Path, "/delivery"):
				_ = jsonwire.Encode(w, apigen.DeliveryResponse{CredentialId: developerID, Revision: 1, SchemaRevision: 1, Keys: []apigen.DeliveredKey{}})
			default:
				http.NotFound(w, r)
			}
		}))
		credential, _ := putDeveloperCredential(t, ios, developerID, time.Now().Add(time.Hour))
		config := "version: 1\ninstance: " + credential.Origin + "\norg: " + developerOrg + "\nproject: " + developerProject + "\nenvironment: " + developerEnv + "\ntargets:\n  api:\n    keys: [key_1]\n    services: [api]\n"
		if err := os.WriteFile(filepath.Join(ios.Workdir, "hikyo-compose.yaml"), []byte(strings.ReplaceAll(config, "\\\n", "\n")), 0o600); err != nil {
			t.Fatal(err)
		}
		pin := `{"org":"acme","project":"shop","env":"` + tc.pinEnv + `"}`
		if err := os.WriteFile(filepath.Join(ios.Workdir, cli.PinFileName), []byte(pin), 0o600); err != nil {
			t.Fatal(err)
		}
		execs := 0
		ios.Exec = func(string, []string, []string) error { execs++; return nil }
		code := cli.Run(t.Context(), ios, []string{"run", "--instance", "local", "--", "true"})
		if tc.ok && (code != cli.ExitOK || execs != 1) {
			t.Fatalf("same target refused: code=%d stderr=%s", code, stderr)
		}
		if !tc.ok && (code != cli.ExitUsage || execs != 0 || !strings.Contains(stderr.String(), "refusing rather than picking one")) {
			t.Fatalf("different target accepted: code=%d stderr=%s", code, stderr)
		}
	}
}

// Where an environment is optional an empty value means a wider scope, so a stale
// name must be refused, never dropped and never sent as a name.
func TestStaleEnvironmentIsRefusedWhereItIsOptional(t *testing.T) {
	for _, args := range [][]string{
		{"audit", "query", "--org", "acme", "--project", "shop", "--env", "ghost"},
		{"access", "grant", "list", "--org", "acme", "--project", "shop", "--env", "ghost"},
	} {
		server := newNameServer(t)
		code, stderr := runNamed(t, server, args...)
		if code != cli.ExitNotFound || !strings.Contains(stderr, `env "ghost" matches no env`) || len(server.requests) != 0 {
			t.Fatalf("%v: code=%d stderr=%s requests=%q", args, code, stderr, server.requests)
		}
	}
}

func writePin(t *testing.T, dir, pin string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, cli.PinFileName), []byte(pin), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A pin a verb never reads makes no request and blocks nothing.
func TestUnusedPinsMakeNoRequestsAndBlockNothing(t *testing.T) {
	for _, tc := range []struct {
		name, pin string
		args      []string
		want      string
		// lists is the exact number of list calls per dimension the verb needs.
		lists map[string]int
	}{
		{"dev session list", `{"org":"acme","project":"ghost"}`, []string{"dev", "session", "list"}, "GET /api/v1/auth/developer-credentials", map[string]int{}},
		{"dev session revoke", `{"org":"acme","project":"ghost"}`, []string{"dev", "session", "revoke", "--all"}, "DELETE /api/v1/auth/developer-credentials", map[string]int{}},
		{"reencrypt", `{"org":"acme","project":"shop","env":"ghost"}`, []string{"reencrypt"}, "POST " + nameBase + "/reencrypt", map[string]int{"orgs": 1, "projects": 1}},
		{"scim binding list", `{"org":"acme","project":"ghost","env":"ghost"}`, []string{"scim", "binding", "list"}, "GET /api/v1/orgs/" + nameOrgID + "/scim", map[string]int{"orgs": 1}},
		{"pki profile bind, project-wide", `{"org":"acme","project":"shop","env":"ghost"}`, []string{"pki", "profile", "bind", "pfl_1"}, "/bindings", map[string]int{"orgs": 1, "projects": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newNameServer(t)
			ios, _, stderr := definitionsTestIO(t, server)
			writePin(t, ios.Workdir, tc.pin)
			code := cli.Run(t.Context(), ios, append(tc.args, "--instance", "local"))
			if code != cli.ExitOK || strings.Contains(stderr.String(), "matches no") {
				t.Fatalf("an unused pin blocked the verb: code=%d stderr=%s", code, stderr)
			}
			for _, dim := range []string{"orgs", "projects", "environments"} {
				if server.lists[dim] != tc.lists[dim] {
					t.Fatalf("%s list calls=%d, want %d (all: %v)", dim, server.lists[dim], tc.lists[dim], server.lists)
				}
			}
			if tc.want != "" {
				server.saw(t, tc.want)
			}
		})
	}
}

func TestIncidentOpenForAnAdapterResolvesHierarchyNames(t *testing.T) {
	server := newNameServer(t)
	if code, stderr := runNamed(t, server, "incident", "open", "--scope", "adapter", "--adapter", "adp_1", "--org", "acme", "--project", "shop"); code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, `"org":"`+nameOrgID+`"`)
	server.saw(t, `"project":"`+nameProjID+`"`)
}

func TestAccessRuleQualifiersMatchWhicheverSpellingTheProjectUsed(t *testing.T) {
	for _, args := range [][]string{
		{"--in-project", "shop", "--only-env", nameProjID + ":development"},
		{"--in-project", nameProjID, "--only-env", "shop:development"},
		{"--in-project", "shop", "--only-env", "shop:development"},
	} {
		server := newNameServer(t)
		code, stderr := runNamed(t, server, append([]string{"access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read"}, args...)...)
		if code != cli.ExitOK {
			t.Fatalf("%v: code=%d stderr=%s", args, code, stderr)
		}
		server.saw(t, `"environment":"`+nameDevID+`"`)
	}
}

// A project selected by name keeps its binding through to the request: the
// qualifier is stripped, never left behind as part of a literal folder path.
func TestAccessRuleFolderQualifierOfANamedDefaultProjectIsNeverLiteral(t *testing.T) {
	server := newNameServer(t)
	ios, _, stderr := definitionsTestIO(t, server)
	writePin(t, ios.Workdir, `{"org":"acme","project":"shop"}`)
	code := cli.Run(t.Context(), ios, []string{"access", "rule", "add", "--principal", "usr_1", "--capability", "read", "--except-folder", "shop:secrets", "--instance", "local"})
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, `"folder":"secrets"`)
	server.mu.Lock()
	defer server.mu.Unlock()
	for _, r := range server.requests {
		if strings.Contains(r, "shop:secrets") {
			t.Fatalf("the qualifier was sent as a literal folder path: %s", r)
		}
	}
}

func TestAccessRuleKeySelectorsShareOneCataloguePerProject(t *testing.T) {
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read",
		"--in-project", "shop", "--only-key", "API_HOST", "--only-key", "shop:API_HOST", "--only-key", "DB_URL")
	if code != cli.ExitOK || server.lists["keys"] != 1 {
		t.Fatalf("code=%d key catalogue fetches=%d stderr=%s", code, server.lists["keys"], stderr)
	}
	server.saw(t, `"key":"`+nameKeyID+`"`)
	server.saw(t, `"key":"key_01989abc-def0-7123-8123-0000000000d2"`)
}

// A refused or failed lookup is reported as it is, never replaced by a guessed ID.
func TestListRefusalSurfacesInsteadOfBeingGuessedAsAnID(t *testing.T) {
	for _, env := range []string{"development", "env_staging"} {
		server := newNameServer(t)
		server.failEnvList = true
		code, stderr := runNamed(t, server, "values", "diff", "--org", "acme", "--project", "shop", "--left", env, "--right", "production")
		if code == cli.ExitOK || !strings.Contains(stderr, "read required") || len(server.requests) != 0 {
			t.Fatalf("%s: code=%d stderr=%s requests=%q", env, code, stderr, server.requests)
		}
	}
}

func TestAccessRuleProjectNamedLikeAnIDResolvesAsAName(t *testing.T) {
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read", "--in-project", "prj_web")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, `"projects":["`+nameProj3ID+`"]`)
}

// A folder item's X: prefix is always a project qualifier. A typo must be refused,
// never sent as a literal folder that matches nothing and leaves the real one reachable.
func TestAccessRuleFolderQualifierTypoIsRefused(t *testing.T) {
	for _, flag := range []string{"--except-folder", "--only-folder"} {
		server := newNameServer(t)
		code, stderr := runNamed(t, server, "access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read",
			"--in-project", "shop", flag, "shp:secrets")
		if code != cli.ExitUsage || !strings.Contains(stderr, `"shp" before the colon is not a project this rule names`) || len(server.requests) != 0 {
			t.Fatalf("%s: code=%d stderr=%s requests=%q", flag, code, stderr, server.requests)
		}
	}
	// A project selected by ID does not make its name a qualifier: `shop:secrets`
	// must not quietly become `secrets`. The literal path needs an explicit qualifier.
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read",
		"--in-project", nameProjID, "--except-folder", "shop:secrets")
	if code != cli.ExitUsage || !strings.Contains(stderr, `"shop" before the colon is not a project this rule names`) || len(server.requests) != 0 {
		t.Fatalf("code=%d stderr=%s requests=%q", code, stderr, server.requests)
	}
	server = newNameServer(t)
	if code, stderr = runNamed(t, server, "access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read",
		"--in-project", nameProjID, "--except-folder", nameProjID+":shop:secrets"); code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, `"folder":"shop:secrets"`)
	// A literal colon in a folder path is written with an explicit qualifier.
	server = newNameServer(t)
	code, stderr = runNamed(t, server, "access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read",
		"--in-project", "shop", "--except-folder", "shop:a:b")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, `"folder":"a:b"`)
}

func TestAccessWhoCanResolvesNamesAndTheKey(t *testing.T) {
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "access", "who-can", "--permission", "read", "--org", "acme", "--project", "shop", "--env", "development", "--key", "API_HOST")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, "GET "+nameBase+"/environments/"+nameDevID+"/access?key="+nameKeyID+"&permission=read")
}

// A rule over all projects applies its folders in every project, so a colon in a
// folder item (a qualifier, a typo, or a colon path) is refused before any request.
func TestAllProjectsRuleRefusesColonInFolderItems(t *testing.T) {
	for _, flag := range []string{"--only-folder", "--except-folder"} {
		for _, item := range []string{"shp:secrets", "shop:secrets", nameProjID + ":secrets", "a:b"} {
			server := newNameServer(t)
			code, stderr := runNamed(t, server, "access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read",
				"--all-projects", flag, item)
			if code != cli.ExitUsage || !strings.Contains(stderr, "drop the PROJECT: qualifier") || !strings.Contains(stderr, "--literal-folders") || server.served != 0 {
				t.Fatalf("%s %s: code=%d served=%d stderr=%s", flag, item, code, server.served, stderr)
			}
		}
	}
	// Without a colon the rule still reaches every project.
	server := newNameServer(t)
	if code, stderr := runNamed(t, server, "access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read",
		"--all-projects", "--except-folder", "secrets"); code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, `"folder":"secrets"`)
}

// An empty qualifier (a leading colon) is refused, never sent as a literal item.
func TestRuleItemsWithAnEmptyQualifierAreRefused(t *testing.T) {
	for _, args := range [][]string{
		{"--in-project", "shop", "--only-folder", ":secrets"},
		{"--in-project", "shop", "--except-folder", ":secrets"},
		{"--in-project", "shop", "--only-key", ":API_HOST"},
		{"--in-project", "shop", "--only-env", ":development"},
	} {
		server := newNameServer(t)
		code, stderr := runNamed(t, server, append([]string{"access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read"}, args...)...)
		if code != cli.ExitUsage || !strings.Contains(stderr, "may not start with a colon") || server.served != 0 {
			t.Fatalf("%v: code=%d served=%d stderr=%s", args, code, server.served, stderr)
		}
	}
}

// No input the previous CLI accepted changes meaning: a folder item with a colon
// under --all-projects is refused (not reinterpreted, not stripped), and the
// explicit opt-in --literal-folders sends every item byte for byte, once per
// project, with the all-projects selector so future projects stay covered.
func TestAllProjectsLiteralFoldersSendsItemsUnchanged(t *testing.T) {
	for _, flag := range []string{"--except-folder", "--only-folder"} {
		for _, item := range []string{":secrets", ":shop:secrets", "shop:secrets", "shp:secrets", "a:b"} {
			server := newNameServer(t)
			code, stderr := runNamed(t, server, "access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read",
				"--all-projects", flag, item)
			if code != cli.ExitUsage || !strings.Contains(stderr, "--literal-folders") || server.served != 0 {
				t.Fatalf("%s %s without the flag: code=%d served=%d stderr=%s", flag, item, code, server.served, stderr)
			}
			server = newNameServer(t)
			code, stderr = runNamed(t, server, "access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read",
				"--all-projects", "--literal-folders", flag, item)
			if code != cli.ExitOK {
				t.Fatalf("%s %s with the flag: code=%d stderr=%s", flag, item, code, stderr)
			}
			server.saw(t, `"project_mode":"all"`)
			server.mu.Lock()
			var post string
			for _, r := range server.requests {
				if strings.HasPrefix(r, "POST") && strings.Contains(r, "/rules") {
					post = r
				}
			}
			server.mu.Unlock()
			if strings.Count(post, `"folder":"`+item+`"`) != 3 {
				t.Fatalf("%s %s: the item must be sent unchanged for each of the 3 projects: %s", flag, item, post)
			}
		}
	}
}

// For a rule over selected projects the flag keeps the same promise: every folder
// item is literal and applies in every project of the rule, no qualifier is read.
func TestLiteralFoldersOnASelectedProjectRuleSendsItemsUnchanged(t *testing.T) {
	for _, item := range []string{":secrets", "shop:secrets", "shp:secrets"} {
		server := newNameServer(t)
		code, stderr := runNamed(t, server, "access", "rule", "add", "--org", "acme", "--principal", "usr_1", "--capability", "read",
			"--in-project", "shop", "--literal-folders", "--except-folder", item)
		if code != cli.ExitOK {
			t.Fatalf("%s: code=%d stderr=%s", item, code, stderr)
		}
		server.saw(t, `"folder":"`+item+`"`)
	}
}
