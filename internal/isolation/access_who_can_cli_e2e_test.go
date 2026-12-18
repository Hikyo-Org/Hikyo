package isolation

import (
	"bytes"
	"flag"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/cli"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

var updateWhoCan = flag.Bool("update-who-can", false, "rewrite the who-can goldens")

// `hikyo access who-can` against the real server: the CLI prints the
// chokepoint's answer for grants and rules, people and machines, excepts by
// environment name across two projects (one of the excepted environments
// created after the rules) and Reveal without See. The JSON goldens are the
// shared fixtures the WebUI's "Who can...?" test renders
// (web/src/routes/accessRules/whoCanParity.test.tsx).
func TestAccessWhoCanCLI(t *testing.T) {
	forEngines(t, runAccessWhoCanCLI)
}

func runAccessWhoCanCLI(t *testing.T, db *store.DB) {
	e := newAccessWireEnv(t, db)
	srv := httptest.NewTLSServer(e.srv.Config.Handler)
	t.Cleanup(srv.Close)

	id := func(prefix string, n int) string {
		return fmt.Sprintf("%s_0193f0b4-1f2a-7c31-9c1e-%012d", prefix, n)
	}
	sibling, prodA, devB, prodB := id("prj", 1), id("env", 11), id("env", 12), id("env", 13)
	lead, shut, blind, revealer, reader := id("usr", 21), id("usr", 22), id("usr", 23), id("usr", 24), id("usr", 25)
	machine := id("mch", 31)

	environment := func(env, project, name string, order int) {
		t.Helper()
		execRaw(t, db, fmt.Sprintf(`INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) `+
			`VALUES ('%s', '%s', '%s', '%s', '', %s, %d)`, env, e.org, project, name, ts, order))
	}
	execRaw(t, db, fmt.Sprintf(`INSERT INTO projects (id, org_id, name, created_at) VALUES ('%s', '%s', 'sibling', %s)`, sibling, e.org, ts))
	environment(prodA, e.project, "prod", 1)
	environment(devB, sibling, "dev", 0)
	for _, p := range []string{lead, shut, blind, revealer, reader} {
		execRaw(t, db, fmt.Sprintf(`INSERT INTO principals (id, kind, created_at) VALUES ('%s', 'human', %s)`, p, ts))
	}
	execRaw(t, db, fmt.Sprintf(`INSERT INTO principals (id, kind, class, created_at) VALUES ('%s', 'machine', 'automation', %s)`, machine, ts))
	execRaw(t, db, fmt.Sprintf(`INSERT INTO service_accounts (id, principal_id, org_id, project_id, name, kind, created_at, created_by) `+
		`VALUES ('%s', '%s', '%s', '%s', 'deploy', 'automation', %s, '%s')`, id("sa", 41), machine, e.org, e.project, ts, e.admin))

	admin := service.LocalPrincipal(e.admin)
	org, project := domain.OrgID(e.org), domain.ProjectID(e.project)
	rules := &service.Rules{DB: db}
	grants := grantSvc(db)
	var replace []string
	rule := func(target string, capability domain.Capability, where domain.Where) {
		t.Helper()
		view, err := rules.Create(t.Context(), admin, service.RuleSpec{Target: domain.PrincipalID(target), Capability: capability, Org: org, Where: where})
		if err != nil {
			t.Fatalf("create %s rule: %v", capability, err)
		}
		replace = append(replace, view.ID, id("rul", 51+len(replace)/2))
	}
	grant := func(target string, capability domain.Capability) {
		t.Helper()
		if _, err := grants.Create(t.Context(), admin, service.GrantSpec{
			Target: domain.PrincipalID(target), Capability: capability, Scope: scopeProject(org, project)}); err != nil {
			t.Fatalf("grant %s: %v", capability, err)
		}
	}
	both := []domain.ProjectID{project, domain.ProjectID(sibling)}
	allButProd := domain.Where{Projects: both, EnvMode: domain.AxisAll, EnvNames: []string{"prod"}, KeyMode: domain.AxisAll}
	onlyProdDB := domain.Where{Projects: both, EnvMode: domain.AxisOnly, EnvNames: []string{"prod"}, KeyMode: domain.AxisOnly,
		Keys: map[domain.ProjectID][]domain.RuleKeyItem{project: {{Folder: "db", IsFolder: true}}, domain.ProjectID(sibling): {{Folder: "db", IsFolder: true}}}}
	everywhere := domain.Where{Projects: []domain.ProjectID{project}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll}

	rule(lead, domain.CapPublish, onlyProdDB)
	rule(shut, domain.CapPublish, allButProd)
	rule(shut, domain.CapRead, allButProd)
	rule(shut, domain.CapReveal, allButProd)
	rule(blind, domain.CapReveal, everywhere)
	rule(machine, domain.CapPublish, everywhere)
	allButDB := everywhere
	allButDB.Keys = map[domain.ProjectID][]domain.RuleKeyItem{project: {{Folder: "db", IsFolder: true}}}
	rule(reader, domain.CapReveal, allButDB)
	// Blind holds See in the other environment only.
	rule(blind, domain.CapRead, domain.Where{Projects: []domain.ProjectID{project}, EnvMode: domain.AxisOnly, EnvNames: []string{"wire-env"}, KeyMode: domain.AxisAll})
	// A second reveal rule of shut's leaves prod's db key out another way.
	rule(shut, domain.CapReveal, allButDB)
	grant(revealer, domain.CapRead)
	grant(revealer, domain.CapReveal)
	grant(reader, domain.CapRead)

	dbKey := id("key", 64)
	execRaw(t, db, fmt.Sprintf(`INSERT INTO keys (id, org_id, project_id, name, folder_path, classification, description, deprecated, deprecation_note, declaration, required_mode, forbidden_mode, created_at) `+
		`VALUES ('%s', '%s', '%s', 'DB_PASSWORD', 'db', 'secret', '', FALSE, '', '{"rule":{"type":"string"}}', 'none', 'none', %s)`, dbKey, e.org, e.project, ts))
	// The second prod exists only now, after every rule that names it.
	environment(prodB, sibling, "prod", 1)

	stateDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	ios := cli.IO{Stdout: &stdout, Stderr: &stderr, Workdir: t.TempDir(), Env: cli.Env{Getenv: func(k string) string {
		if k == "HIKYO_STATE_DIR" {
			return stateDir
		}
		return ""
	}}}
	state, err := cli.NewState(ios.Env)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Trust().Put(cli.TrustEntry{Name: "fixture", Origin: srv.URL, SPKIPin: cli.SPKIFingerprint(srv.Certificate())}); err != nil {
		t.Fatal(err)
	}
	if err := state.PutSession(cli.SessionArtifact{Instance: "fixture", Origin: srv.URL, Token: e.token, Principal: string(e.admin)}); err != nil {
		t.Fatal(err)
	}
	whoCan := func(want int, projectID, env string, args ...string) string {
		t.Helper()
		stdout.Reset()
		stderr.Reset()
		args = append([]string{"access", "who-can", "--instance", "fixture", "--org", e.org, "--project", projectID, "--env", env}, args...)
		if code := cli.Run(t.Context(), ios, args); code != want {
			t.Fatalf("%v: exit %d, want %d: %s", args, code, want, &stderr)
		}
		return stdout.String()
	}

	// Ids minted per run are replaced by stable ones, so the goldens are fixed.
	stable := strings.NewReplacer(append(replace,
		e.org, id("org", 61), e.project, id("prj", 62), string(e.admin), id("usr", 63))...)
	golden := func(name, got string) {
		t.Helper()
		path := filepath.Join("..", "cli", "testdata", name)
		got = stable.Replace(got)
		if *updateWhoCan {
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Fatalf("%s:\n%s\nwant:\n%s", name, got, want)
		}
	}
	golden("who-can-publish.json", whoCan(cli.ExitOK, e.project, prodA, "--permission", "publish", "--key", dbKey, "-o", "json"))
	golden("who-can-reveal.json", whoCan(cli.ExitOK, e.project, prodA, "--permission", "reveal", "--key", dbKey, "-o", "json"))
	// The same question in the project's other environment.
	golden("who-can-reveal-unprotected.json", whoCan(cli.ExitOK, e.project, e.env, "--permission", "reveal", "--key", dbKey, "-o", "json"))
	golden("who-can-reveal-table.txt", whoCan(cli.ExitOK, e.project, prodA, "--permission", "reveal", "--key", dbKey))
	golden("who-can-publish-table.txt", whoCan(cli.ExitOK, e.project, prodA, "--permission", "publish"))

	// Names bind in the sibling too: its later prod is excepted like the first,
	// and its dev is not.
	line := func(out, principal string) string {
		t.Helper()
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, principal) {
				return strings.Join(strings.Fields(l), " ")
			}
		}
		t.Fatalf("%s missing from:\n%s", principal, out)
		return ""
	}
	later := whoCan(cli.ExitOK, sibling, prodB, "--permission", "publish")
	if got := line(later, shut); !strings.HasPrefix(got, "excepted ") || !strings.HasSuffix(got, "except env:"+prodB) {
		t.Fatalf("except-prod rule on the later prod = %q", got)
	}
	if got := line(later, lead); !strings.HasPrefix(got, "excepted ") || !strings.HasSuffix(got, "limited by a folder or key restriction, check a specific key with --key") {
		t.Fatalf("only-prod folder rule on the later prod = %q", got)
	}
	dev := whoCan(cli.ExitOK, sibling, devB, "--permission", "publish")
	if got := line(dev, shut); !strings.HasPrefix(got, "can ") {
		t.Fatalf("except-prod rule on dev = %q", got)
	}

	whoCan(cli.ExitUsage, e.project, prodA)
	whoCan(cli.ExitUsage, e.project, prodA, "--permission", "publish", "--key", "")
}
