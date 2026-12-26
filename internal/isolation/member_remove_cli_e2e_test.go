package isolation

import (
	"bytes"
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/cli"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// `hikyo access member remove` against the real server (#1832). Removing
// yourself is the case a loop of single revocations cannot finish: the first
// one ends the session the next one needs.
func TestAccessMemberRemoveCLI(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		e := newAccessWireEnv(t, db)
		srv := httptest.NewTLSServer(e.srv.Config.Handler)
		t.Cleanup(srv.Close)
		org := domain.OrgID(e.org)

		leaver := domain.PrincipalID("usr_0193f0b4-1f2a-7c31-9c1e-000000000071")
		execRaw(t, db, fmt.Sprintf(`INSERT INTO principals (id, kind, created_at) VALUES ('%s', 'human', %s)`, leaver, ts))
		admin := service.LocalPrincipal(e.admin)
		if _, err := grantSvc(db).ApplyTemplate(t.Context(), admin, domain.TemplateAdmin, leaver, domain.Scope{Org: org}); err != nil {
			t.Fatal(err)
		}
		if _, err := (&service.Rules{DB: db}).Create(t.Context(), admin, service.RuleSpec{
			Target: leaver, Capability: domain.CapRead, Org: org,
			Where: domain.Where{Projects: []domain.ProjectID{domain.ProjectID(e.project)}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll},
		}); err != nil {
			t.Fatal(err)
		}

		out, code := removeMemberCLI(t, srv, e.org, mintStrongSession(t, db, leaver), leaver, "")
		left := queryInt(t, db, `SELECT COUNT(*) FROM grants WHERE principal_id = '`+string(leaver)+`'`)
		rules := queryInt(t, db, `SELECT COUNT(*) FROM rules WHERE principal_id = '`+string(leaver)+`'`)
		if code != cli.ExitOK || left != 0 || rules != 0 {
			t.Fatalf("exit %d with %d grants and %d rules left: %s", code, left, rules, out)
		}
		if !strings.Contains(out, "Removed "+string(leaver)) || !strings.Contains(out, "offboarding-report "+string(leaver)+" --org "+e.org+" --project PROJECT_ID") {
			t.Fatalf("output does not say what was removed and what to run next: %s", out)
		}

		// --org does not clear an inherited project: the command then revokes only
		// what it lists there, and must say so.
		for _, scope := range []domain.Scope{{Org: org}, {Org: org, Project: domain.ProjectID(e.project)}} {
			if _, err := grantSvc(db).Create(t.Context(), admin, service.GrantSpec{Target: leaver, Capability: domain.CapPin, Scope: scope}); err != nil {
				t.Fatal(err)
			}
		}
		out, code = removeMemberCLI(t, srv, e.org, mintStrongSession(t, db, e.admin), leaver, e.project)
		left = queryInt(t, db, `SELECT COUNT(*) FROM grants WHERE principal_id = '`+string(leaver)+`'`)
		if code != cli.ExitOK || left != 1 || !strings.Contains(out, "only: the project comes from") {
			t.Fatalf("inherited project: exit %d with %d grants left: %s", code, left, out)
		}
	})
}

// removeMemberCLI runs the command as the bearer of token, with project (when
// set) inherited from the environment, and returns its combined output and exit
// code.
func removeMemberCLI(t *testing.T, srv *httptest.Server, org, token string, target domain.PrincipalID, project string) (string, int) {
	t.Helper()
	stateDir := t.TempDir()
	var out bytes.Buffer
	ios := cli.IO{Stdout: &out, Stderr: &out, Workdir: t.TempDir(), Env: cli.Env{Getenv: func(k string) string {
		return map[string]string{"HIKYO_STATE_DIR": stateDir, "HIKYO_PROJECT": project}[k]
	}}}
	state, err := cli.NewState(ios.Env)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Trust().Put(cli.TrustEntry{Name: "fixture", Origin: srv.URL, SPKIPin: cli.SPKIFingerprint(srv.Certificate())}); err != nil {
		t.Fatal(err)
	}
	if err := state.PutSession(cli.SessionArtifact{Instance: "fixture", Origin: srv.URL, Token: token, Principal: "caller"}); err != nil {
		t.Fatal(err)
	}
	args := []string{"access", "member", "remove", "--instance", "fixture", "--org", org, "--principal", string(target)}
	code := cli.Run(t.Context(), ios, args)
	return out.String(), code
}

// mintStrongSession gives a principal a live CLI session that satisfies the
// MFA floor of the membership operations.
func mintStrongSession(t *testing.T, db *store.DB, principal domain.PrincipalID) string {
	t.Helper()
	return mintSession(t, db, principal, `["webauthn","mfa"]`)
}

func mintSession(t *testing.T, db *store.DB, principal domain.PrincipalID, factors string) string {
	t.Helper()
	artifact, verifier, err := crypto.NewArtifact(crypto.ArtifactCLISession)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	generation := queryInt(t, db, "SELECT session_generation FROM principals WHERE id = '"+string(principal)+"'")
	if err := tx.Write(t.Context(), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		epoch, err := az.CredentialEpoch(ctx)
		if err != nil {
			return err
		}
		return az.MintSession(ctx, authz.NewSession{
			ID: fmt.Sprintf("ses_%s_%d", principal, now.UnixNano()), PrincipalID: principal, Verifier: verifier, Artifact: "cli",
			SessionGeneration: generation, CredentialEpoch: epoch,
			AuthMethod: "local-passkey", Factors: factors,
			AuthenticatedAt: now, CreatedAt: now, IdleExpiresAt: now.Add(time.Hour),
			AbsoluteExpiresAt: now.Add(24 * time.Hour), SourceIP: "127.0.0.1", UserAgent: "member-remove-e2e",
		})
	}); err != nil {
		t.Fatalf("mint session: %v", err)
	}
	return artifact
}
