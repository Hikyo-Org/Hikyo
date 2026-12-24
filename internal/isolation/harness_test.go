// Package isolation is the cross-tenant probe harness and the home of the
// tenant-isolation ADR's 13 CI invariants (#44). Probes run at the service
// layer — the chokepoint under test — on a fixed fixture set: two
// organizations, a human principal in org B probing org A's objects
// (cross-org axis), and a machine principal confined to one project probing
// a sibling project (cross-project axis; org-level probes alone never
// exercise it). Every store call in this harness goes through authorize():
// there is no test-only mint hook.
//
// The suite runs on sqlite always and on postgres via
// HIKYO_TEST_POSTGRES_DSN, failing loudly in CI when the DSN is unset — the
// postgres leg cannot go vacuously green.
package isolation

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/keyring"
)

// adminOpts describes the per-suite identity and authentication configuration
// while bootstrapAdmin owns the shared first-administrator ceremony.
type adminOpts struct {
	username    string
	displayName string
	password    string
	auth        *service.Auth
	login       bool
}

type admin struct {
	auth      *service.Auth
	boot      service.BootstrapResult
	accountID string
	token     string
	password  string
}

// bootstrapAdmin creates the first administrator, establishes its password,
// and optionally logs in. BootstrapResult is the source of truth for account
// and principal identity; callers must not re-derive either through SQL.
func bootstrapAdmin(t *testing.T, db *store.DB, opts adminOpts) admin {
	t.Helper()
	auth := opts.auth
	if auth == nil {
		auth = authService(t, db)
	}
	boot, err := auth.BootstrapAdmin(t.Context(), opts.username, opts.displayName, "terminal")
	if err != nil {
		t.Fatalf("bootstrap admin: %v", err)
	}
	if err := auth.EstablishCredential(t.Context(), boot.Authority, opts.password); err != nil {
		t.Fatalf("establish credential: %v", err)
	}
	// These fixtures exercise other behaviour with sessions that predate DEC-24;
	// the enforced posture has its own suite.
	setInstanceStepUp(t, db, false)

	result := admin{
		auth:      auth,
		boot:      boot,
		accountID: boot.AccountID,
		password:  opts.password,
	}
	if !opts.login {
		return result
	}
	login, err := auth.LocalLogin(t.Context(), opts.username, opts.password, service.ArtifactCLI)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	result.token = login.SessionToken
	return result
}

// authService builds a real Auth against the harness database: a live
// keyring (verifiers are envelope-encrypted, so there is nothing to fake) and
// a real admission limiter. The Argon2id cost is dialled to the production
// floor because the flow exercises it only a handful of times.
func authService(t *testing.T, db *store.DB) *service.Auth {
	return authServiceWithKeyring(t, db)
}

// authServiceWithKeyring is authService plus access to the keyring it loaded.
// The keyring hierarchy is minted once per datastore under one root.
func authServiceWithKeyring(t *testing.T, db *store.DB) *service.Auth {
	t.Helper()
	kr := probeKeyring(t, db)
	return authServiceForKeyring(t, db, kr)
}

func authServiceForKeyring(t *testing.T, db *store.DB, kr *crypto.Keyring) *service.Auth {
	t.Helper()
	limiter, err := admission.New(admission.Config{ArgonMemoryKiB: crypto.PasswordFloor.MemoryKiB})
	if err != nil {
		t.Fatal(err)
	}
	return &service.Auth{DB: db, Keyring: kr, KDF: crypto.PasswordFloor, Admission: limiter}
}

// reloadProbeKeyring models another process loading the shared hierarchy from
// the same root authority. It intentionally returns a distinct keyring object.
func reloadProbeKeyring(t *testing.T, db *store.DB) *crypto.Keyring {
	t.Helper()
	probeKeyringMu.Lock()
	registration, ok := probeKeyringRegistry[db]
	if !ok {
		probeKeyringMu.Unlock()
		t.Fatal("reload probe keyring: datastore has no registered root")
	}
	root := bytes.Clone(registration.root)
	probeKeyringMu.Unlock()
	kr, err := crypto.LoadKeyring(t.Context(), &keyring.Store{DB: db}, root)
	if err != nil {
		t.Fatalf("reload probe keyring: %v", err)
	}
	if kr == registration.keyring {
		t.Fatal("reload probe keyring returned the original process object")
	}
	return kr
}

func queryString(t *testing.T, db *store.DB, q string) string {
	t.Helper()
	var s string
	var err error
	if db.Engine() == store.EnginePostgres {
		err = db.PG().QueryRow(t.Context(), q).Scan(&s)
	} else {
		err = db.SQLiteRead().QueryRowContext(t.Context(), q).Scan(&s)
	}
	if err != nil {
		t.Fatalf("query %q: %v", q, err)
	}
	return s
}

// Fixture principals.
const (
	alice  = domain.PrincipalID("usr_alice")  // human, org A: read/edit/definitions-edit/manage-projects
	bob    = domain.PrincipalID("usr_bob")    // human, org B: same shape — the cross-org prober
	root   = domain.PrincipalID("usr_root")   // human, instance-config + read at instance scope
	nobody = domain.PrincipalID("usr_nobody") // human, no grants at all
	mchA1  = domain.PrincipalID("mch_a1")     // machine, confined to (org A, project A1) — the cross-project prober
	reader = domain.PrincipalID("usr_reader") // human, org A, exactly `read` — the least-privilege prober
	// custodian holds the value model's full authority in org A: read, edit,
	// publish, reveal, definitions-edit. It exists so a value probe's
	// "genuinely missing" twin is AUTHORIZED-but-missing.
	custodian = domain.PrincipalID("usr_custodian")
)

// Fixture chain.
const (
	orgA  = domain.OrgID("org_a")
	orgB  = domain.OrgID("org_b")
	prjA1 = domain.ProjectID("prj_a1")
	prjA2 = domain.ProjectID("prj_a2")
	prjB1 = domain.ProjectID("prj_b1")
	envA1 = domain.EnvID("env_a1")
	envA2 = domain.EnvID("env_a2")
	envB1 = domain.EnvID("env_b1")
	// Key-catalogue fixtures (#49). One key per fixture project, so a key probe
	// addresses a row that genuinely EXISTS and fails only at the boundary —
	// the difference between proving isolation and proving a typo.
	keyA1 = "key_a1"
	keyA2 = "key_a2"
)

// Microsecond width, because the authn resolver's decodeTime parses grant and
// origin timestamps with a fixed-width layout, and RFC3339Nano (which the
// tenant tables use) accepts it too — one literal, both readers.
const ts = "'2026-01-01T00:00:00.000000Z'"

var fixtureSQL = []string{
	`INSERT INTO orgs (id, name, active, metadata, created_at) VALUES ('org_a', 'org-a', TRUE, '{}', ` + ts + `)`,
	`INSERT INTO orgs (id, name, active, metadata, created_at) VALUES ('org_b', 'org-b', TRUE, '{}', ` + ts + `)`,
	`INSERT INTO projects (id, org_id, name, created_at) VALUES ('prj_a1', 'org_a', 'a1', ` + ts + `)`,
	`INSERT INTO projects (id, org_id, name, created_at) VALUES ('prj_a2', 'org_a', 'a2', ` + ts + `)`,
	`INSERT INTO projects (id, org_id, name, created_at) VALUES ('prj_b1', 'org_b', 'b1', ` + ts + `)`,
	// The key-catalogue revision row is born with a project (#49). These
	// projects are seeded with raw SQL rather than through projects.Create, so
	// the row must be seeded too: without it EVERY catalogue mutation here
	// fails on the revision bump, and a probe that passes because the fixture
	// is broken proves nothing about the boundary it names.
	`INSERT INTO project_schema_revisions (org_id, project_id, revision) VALUES ('org_a', 'prj_a1', 0)`,
	`INSERT INTO project_schema_revisions (org_id, project_id, revision) VALUES ('org_a', 'prj_a2', 0)`,
	`INSERT INTO project_schema_revisions (org_id, project_id, revision) VALUES ('org_b', 'prj_b1', 0)`,
	`INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_a1', 'org_a', 'prj_a1', 'dev', '', ` + ts + `, 0)`,
	`INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_a2', 'org_a', 'prj_a2', 'dev', '', ` + ts + `, 0)`,
	`INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_b1', 'org_b', 'prj_b1', 'dev', '', ` + ts + `, 0)`,
	// env_prod is the reauthentication ceremonies' environment. It has to be a
	// REAL row from #55 on: the effective-window seam reads the environment's
	// own protected flag and window, and an environment that does not resolve
	// fails closed at 0 rather than inheriting the instance default — a window
	// opener addressing a nonexistent environment must not be handed the most
	// permissive answer in the system.
	`INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_prod', 'org_a', 'prj_a1', 'prod', '', ` + ts + `, 1)`,
	// Folders (#48): one per fixture project, so a folder probe addresses a row
	// that genuinely exists and fails only at the boundary.
	`INSERT INTO folders (id, org_id, project_id, path, created_at) VALUES ('fld_a1', 'org_a', 'prj_a1', 'shared', ` + ts + `)`,
	`INSERT INTO folders (id, org_id, project_id, path, created_at) VALUES ('fld_a2', 'org_a', 'prj_a2', 'shared', ` + ts + `)`,
	`INSERT INTO folders (id, org_id, project_id, path, created_at) VALUES ('fld_b1', 'org_b', 'prj_b1', 'shared', ` + ts + `)`,
	// Keys (#49): one per fixture project, config-classified so the reveal gate
	// is not what refuses a cross-tenant probe — the tenant boundary must be,
	// or the probe would prove the wrong thing.
	`INSERT INTO keys (id, org_id, project_id, name, folder_path, classification, description, deprecated, deprecation_note, declaration, required_mode, forbidden_mode, group_id, created_at) VALUES ('key_a1', 'org_a', 'prj_a1', 'SHARED_KEY', '', 'config', '', FALSE, '', '{"rule":{"type":"string"}}', 'none', 'none', NULL, ` + ts + `)`,
	`INSERT INTO keys (id, org_id, project_id, name, folder_path, classification, description, deprecated, deprecation_note, declaration, required_mode, forbidden_mode, group_id, created_at) VALUES ('key_a2', 'org_a', 'prj_a2', 'SHARED_KEY', '', 'config', '', FALSE, '', '{"rule":{"type":"string"}}', 'none', 'none', NULL, ` + ts + `)`,
	`INSERT INTO principals (id, kind, created_at) VALUES ('usr_alice', 'human', ` + ts + `)`,
	`INSERT INTO principals (id, kind, created_at) VALUES ('usr_bob', 'human', ` + ts + `)`,
	`INSERT INTO principals (id, kind, created_at) VALUES ('usr_root', 'human', ` + ts + `)`,
	`INSERT INTO principals (id, kind, created_at) VALUES ('usr_nobody', 'human', ` + ts + `)`,
	// The fixture names its own machine class: migration 00010 deliberately
	// backfills nothing (an unclassified machine fails closed), so a fixture
	// that wants an automation credential has to say so.
	`INSERT INTO principals (id, kind, class, created_at) VALUES ('mch_a1', 'machine', 'automation', ` + ts + `)`,
	`INSERT INTO principals (id, kind, created_at) VALUES ('usr_reader', 'human', ` + ts + `)`,
	// alice: org-scope grants in org A.
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_al_read', 'usr_alice', 'read', 'org_a', NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_al_edit', 'usr_alice', 'edit', 'org_a', NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_al_def', 'usr_alice', 'definitions-edit', 'org_a', NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_al_mp', 'usr_alice', 'manage-projects', 'org_a', NULL, NULL, ` + ts + `)`,
	// `publish` joined with #51: an environment is validated and materialized
	// at creation, and every semantic schema change materializes every
	// environment in the project. Alice is the full tenant-editor fixture, so
	// she holds it; the capability-denial probes use their own narrower
	// principals and are unaffected.
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_al_pub', 'usr_alice', 'publish', 'org_a', NULL, NULL, ` + ts + `)`,

	// bob: the same authority, in org B.
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_bo_read', 'usr_bob', 'read', 'org_b', NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_bo_edit', 'usr_bob', 'edit', 'org_b', NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_bo_def', 'usr_bob', 'definitions-edit', 'org_b', NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_bo_mp', 'usr_bob', 'manage-projects', 'org_b', NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_bo_pub', 'usr_bob', 'publish', 'org_b', NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_bo_rev', 'usr_bob', 'reveal', 'org_b', NULL, NULL, ` + ts + `)`,
	// custodian: the value model's full authority in org A (#50) — read, edit,
	// publish, reveal. It is its own principal rather than more grants on
	// alice because alice is the REVEAL-LESS prober the key catalogue's gate
	// tests rely on; widening her would make those pass for the wrong reason.
	`INSERT INTO principals (id, kind, created_at) VALUES ('usr_custodian', 'human', ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_cu_read', 'usr_custodian', 'read', 'org_a', NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_cu_edit', 'usr_custodian', 'edit', 'org_a', NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_cu_pub', 'usr_custodian', 'publish', 'org_a', NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_cu_rev', 'usr_custodian', 'reveal', 'org_a', NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_cu_def', 'usr_custodian', 'definitions-edit', 'org_a', NULL, NULL, ` + ts + `)`,
	// reader: exactly one capability in org A. Every operation whose formula
	// is not `read` must deny them — that is what stops a formula being
	// silently widened to a capability the fixtures happen to hold.
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_rd_read', 'usr_reader', 'read', 'org_a', NULL, NULL, ` + ts + `)`,
	// root: the instance operator.
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_ro_ic', 'usr_root', 'instance-config', NULL, NULL, NULL, ` + ts + `)`,
	// root also holds instance-scope `read`, exactly as the bootstrap admin
	// template seeds it (#47): org.get is tenant-class at org depth (#48), so
	// instance-config alone no longer reads an org row.
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_ro_read', 'usr_root', 'read', NULL, NULL, NULL, ` + ts + `)`,
	// alice additionally holds audit-read in org A (#45): the tenant-trail
	// positive control. reader/bob/nobody deliberately do NOT hold it — the
	// audit denial probes ride on them.
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_al_ar', 'usr_alice', 'audit-read', 'org_a', NULL, NULL, ` + ts + `)`,
	// root additionally holds instance-scope audit-read (#45): the instance
	// trail is grant-evaluated, never route-implied.
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_ro_ar', 'usr_root', 'audit-read', NULL, NULL, NULL, ` + ts + `)`,
	// `rotate-dek` is the tier-3 rotation authority, and `rotate-token-key`
	// rides it: the permission-model ADR's capability set is closed and names four
	// rotation atoms for five rotation verbs, and the root token key is a
	// tier-3 key alongside the DEKs.
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_ro_rd', 'usr_root', 'rotate-dek', NULL, NULL, NULL, ` + ts + `)`,
	// The remaining rotation atoms (#75), each its own grant, so the crypto
	// lifecycle E2E can drive rotate-master-key / reencrypt / rotate-root-key.
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_ro_rm', 'usr_root', 'rotate-master-key', NULL, NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_ro_rr', 'usr_root', 'rotate-root-key', NULL, NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_ro_re', 'usr_root', 'reencrypt', NULL, NULL, NULL, ` + ts + `)`,
	// mch_a1: machine authority confined to project A1.
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_m1_read', 'mch_a1', 'read', 'org_a', 'prj_a1', NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_m1_edit', 'mch_a1', 'edit', 'org_a', 'prj_a1', NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_m1_def', 'mch_a1', 'definitions-edit', 'org_a', 'prj_a1', NULL, ` + ts + `)`,
	// `publish` joined with #51: creating an environment MATERIALIZES its
	// revision 1 before it becomes fetchable, and every semantic schema change
	// materializes every environment in the project. Both are publishes, and
	// both are authorized on the environment they touch. `publish` is on the
	// automation allowlist, so this widens no class boundary.
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_m1_pub', 'mch_a1', 'publish', 'org_a', 'prj_a1', NULL, ` + ts + `)`,

	// The permission-model fixtures (#55). Two member managers at different
	// depths, because the grant-authority rule turns on WHERE the grantor
	// holds `manage-members`, not on which depth they address: orgAdmin may
	// hand out capabilities they do not hold, projectAdmin may not.
	`INSERT INTO principals (id, kind, created_at) VALUES ('usr_orgadmin', 'human', ` + ts + `)`,
	`INSERT INTO principals (id, kind, created_at) VALUES ('usr_prjadmin', 'human', ` + ts + `)`,
	`INSERT INTO principals (id, kind, created_at) VALUES ('usr_grantee', 'human', ` + ts + `)`,
	`INSERT INTO principals (id, kind, class, created_at) VALUES ('mch_workload', 'machine', 'workload', ` + ts + `)`,
	`INSERT INTO principals (id, kind, class, created_at) VALUES ('mch_unclassed', 'machine', NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_oa_mm', 'usr_orgadmin', 'manage-members', 'org_a', NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_oa_ps', 'usr_orgadmin', 'project-settings', 'org_a', NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_oa_read', 'usr_orgadmin', 'read', 'org_a', NULL, NULL, ` + ts + `)`,
	// projectAdmin manages members inside prj_a1 and holds exactly `read`
	// besides — so `read` is the one capability they may hand out and every
	// other one is the project-scope bound's refusal.
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_pa_mm', 'usr_prjadmin', 'manage-members', 'org_a', 'prj_a1', NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_pa_read', 'usr_prjadmin', 'read', 'org_a', 'prj_a1', NULL, ` + ts + `)`,
	// root manages members at instance scope: the operator template's own
	// `manage-members`, and the lockout invariant's instance-scope subject.
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_ro_mm', 'usr_root', 'manage-members', NULL, NULL, NULL, ` + ts + `)`,
	`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_wl_read', 'mch_workload', 'read', 'org_a', 'prj_a1', NULL, ` + ts + `)`,
}

// Permission-model fixture principals (#55).
const (
	orgAdmin = domain.PrincipalID("usr_orgadmin")
	prjAdmin = domain.PrincipalID("usr_prjadmin")
	grantee  = domain.PrincipalID("usr_grantee")
	mchWork  = domain.PrincipalID("mch_workload")
	mchNoCls = domain.PrincipalID("mch_unclassed")
	envProd  = domain.EnvID("env_prod")
)

var orgAScope = domain.Scope{Org: orgA}

// seedOrigins attaches the manual origin every fixture grant needs: a grant
// row with no origin is the state the ADR forbids, and the membership surface
// (an INNER JOIN onto origins) would simply not see it.
func seedOrigins(t *testing.T, db *store.DB) {
	t.Helper()
	execRaw(t, db, `INSERT INTO grant_origins (id, grant_id, kind, subject, created_at) `+
		`SELECT 'gor_' || g.id, g.id, 'manual', g.principal_id, g.created_at FROM grants AS g `+
		`WHERE NOT EXISTS (SELECT 1 FROM grant_origins AS o WHERE o.grant_id = g.id)`)
}

func execRaw(t *testing.T, db *store.DB, stmt string) {
	t.Helper()
	var err error
	if db.Engine() == store.EnginePostgres {
		_, err = db.PG().Exec(t.Context(), stmt)
	} else {
		_, err = db.SQLiteWrite().ExecContext(t.Context(), stmt)
	}
	if err != nil {
		t.Fatalf("raw exec %q: %v", stmt, err)
	}
}

// clearOrgGrants explicitly empties an organisation's membership before a
// fixture exercises org deletion. Production deletion never cascades grants;
// creator-admin seeding means an otherwise empty newly-created org is not
// grant-empty until its membership is released.
func clearOrgGrants(t *testing.T, db *store.DB, org string) {
	t.Helper()
	execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id IN (`+
		`SELECT id FROM grants WHERE org_id = '`+org+`')`)
	execRaw(t, db, `DELETE FROM grants WHERE org_id = '`+org+`'`)
}

func execRawErr(t *testing.T, db *store.DB, stmt string) error {
	t.Helper()
	if db.Engine() == store.EnginePostgres {
		_, err := db.PG().Exec(t.Context(), stmt)
		return err
	}
	_, err := db.SQLiteWrite().ExecContext(t.Context(), stmt)
	return err
}

// execRawFromNextTx runs stmt, called from inside a write transaction (a service
// clock read there), so that it shows from the next transaction on and never in
// this one. On PostgreSQL that transaction's snapshot is already taken (its
// singleton-lease guard reads first), so a commit on another connection is
// invisible to it. SQLite has one write connection, which that transaction holds:
// the statement waits for it, and the pool hands the connection to the waiting
// statement as the transaction ends, before any later transaction gets it.
func execRawFromNextTx(t *testing.T, db *store.DB, stmt string) {
	t.Helper()
	if db.Engine() == store.EnginePostgres {
		execRaw(t, db, stmt)
		return
	}
	pool := db.SQLiteWrite()
	if pool.Stats().InUse == 0 {
		t.Errorf("execRawFromNextTx called outside a write transaction")
		return
	}
	waits := pool.Stats().WaitCount
	done := make(chan struct{})
	// The statement and the wait for it to queue are bounded, so a write
	// transaction that never ends fails the test instead of hanging it.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	go func() {
		defer close(done)
		defer cancel()
		if _, err := pool.ExecContext(ctx, stmt); err != nil {
			t.Errorf("raw exec %q: %v", stmt, err)
		}
	}()
	t.Cleanup(func() { <-done })
	deadline := time.Now().Add(10 * time.Second)
	for pool.Stats().WaitCount == waits {
		if time.Now().After(deadline) {
			t.Fatalf("execRawFromNextTx: %q did not queue behind the open write transaction within 10s", stmt)
		}
		time.Sleep(100 * time.Microsecond)
	}
}

// queryStrings concatenates a single-column text query's rows. It exists for the
// mutation probes' content snapshot: comparing rendered content is what catches
// an unauthorized write that commits and then answers ErrNotFound, which a row
// count cannot see. `||` and ORDER BY behave identically on both engines.
func queryStrings(t *testing.T, db *store.DB, q string) string {
	t.Helper()
	var out strings.Builder
	scan := func(next func() bool, get func(*string) error) {
		for next() {
			var v string
			if err := get(&v); err != nil {
				t.Fatalf("query %q: %v", q, err)
			}
			out.WriteString(v)
		}
	}
	if db.Engine() == store.EnginePostgres {
		rows, err := db.PG().Query(t.Context(), q)
		if err != nil {
			t.Fatalf("query %q: %v", q, err)
		}
		defer rows.Close()
		scan(rows.Next, func(v *string) error { return rows.Scan(v) })
		if err := rows.Err(); err != nil {
			t.Fatalf("query %q: %v", q, err)
		}
		return out.String()
	}
	rows, err := db.SQLiteRead().QueryContext(t.Context(), q)
	if err != nil {
		t.Fatalf("query %q: %v", q, err)
	}
	defer rows.Close()
	scan(rows.Next, func(v *string) error { return rows.Scan(v) })
	if err := rows.Err(); err != nil {
		t.Fatalf("query %q: %v", q, err)
	}
	return out.String()
}

func queryInt(t *testing.T, db *store.DB, q string) int64 {
	t.Helper()
	var n int64
	var err error
	if db.Engine() == store.EnginePostgres {
		err = db.PG().QueryRow(t.Context(), q).Scan(&n)
	} else {
		err = db.SQLiteRead().QueryRowContext(t.Context(), q).Scan(&n)
	}
	if err != nil {
		t.Fatalf("query %q: %v", q, err)
	}
	return n
}

var fixtureTables = []string{
	"orgs", "projects", "environments", "folders", "principals", "grants", "grant_origins",
	// The key catalogue (#49). project_schema_revisions is here too: an
	// unauthorized mutation that rolled its write back but left the revision
	// advanced would be a pinned input moving for nothing.
	"keys", "key_groups", "key_presence_environments", "project_schema_revisions",
	// The value model (#50).
	"value_entries",
	// Revisions and drafts (#51): a rolled-back mutation must leave no draft,
	// no snapshot, no payload row and no lineage row behind.
	"pending_changes", "snapshots", "snapshot_entries", "revision_key_changes",
	"revision_pins",
}

// rowCounts is the row-diff half of the no-side-effect assertion.
func rowCounts(t *testing.T, db *store.DB) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, table := range fixtureTables {
		out[table] = queryInt(t, db, "SELECT COUNT(*) FROM "+table)
	}
	return out
}

// openSQLite and openPostgres open a copy of the shared schema template, at
// most one per test; openDistinct's opener gives an installation of its own.
func openSQLite(t *testing.T) *store.DB {
	t.Helper()
	return openEngine(t, store.EngineSQLite, openIsolationFixture)
}

func openPostgres(t *testing.T) *store.DB {
	t.Helper()
	return openEngine(t, store.EnginePostgres, openIsolationFixture)
}

// openObservedPostgres opens the seeded fixture on ONE simple-protocol session
// and hands its wire trace to observer, so a test counts what the real service
// call sends. Holding every spare pool slot leaves no unobserved session.
func openObservedPostgres(t *testing.T, observer io.Writer) *store.DB {
	t.Helper()
	u, err := url.Parse(postgresTestDSN(t))
	if err != nil {
		t.Fatal("invalid test DSN")
	}
	q := u.Query()
	q.Set("default_query_exec_mode", "simple_protocol")
	u.RawQuery = q.Encode()
	t.Setenv("HIKYO_TEST_POSTGRES_DSN", u.String())
	db := seededDB(t, openPostgres)
	var spares []*pgxpool.Conn
	t.Cleanup(func() {
		for _, held := range spares {
			held.Release()
		}
	})
	for i := int32(1); i < db.PG().Config().MaxConns; i++ {
		held, err := db.PG().Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		spares = append(spares, held)
	}
	held, err := db.PG().Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	held.Conn().PgConn().Frontend().Trace(observer, pgproto3.TracerOptions{SuppressTimestamps: true})
	held.Release()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		held, err := db.PG().Acquire(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		held.Conn().PgConn().Frontend().Untrace()
		held.Release()
	})
	return db
}

func openDistinct(engine store.Engine) func(*testing.T) *store.DB {
	return func(t *testing.T) *store.DB {
		t.Helper()
		return openEngine(t, engine, openDistinctIsolationFixture)
	}
}

func openEngine(t *testing.T, engine store.Engine, open func(*testing.T, store.Config) (*store.DB, error)) *store.DB {
	t.Helper()
	cfg := store.Config{Engine: engine}
	if engine == store.EnginePostgres {
		cfg.DSN = postgresTestDSN(t)
	} else {
		cfg.Path = filepath.Join(t.TempDir(), "isolation.db")
	}
	db, err := open(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// postgresTestDSN returns the configured base DSN, failing loudly in CI when
// it is unset (the postgres leg must never vacuously skip there) and skipping
// locally otherwise. It only names the server: tests work in databases of their own.
func postgresTestDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("HIKYO_TEST_POSTGRES_DSN")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI run without HIKYO_TEST_POSTGRES_DSN: the postgres leg must not silently skip in CI")
		}
		t.Skip("HIKYO_TEST_POSTGRES_DSN not set")
	}
	return dsn
}

// freshPostgres creates an empty database on the test server, drops it when t
// ends and returns its DSN. Every caller owns its database, so no test resets
// or races another's. Needs CREATE DATABASE rights, which the CI service user
// and any scratch container have.
func freshPostgres(t *testing.T) string {
	t.Helper()
	dsn := postgresTestDSN(t)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse postgres DSN: %v", err)
	}
	database := fmt.Sprintf("hikyo_isolation_%x", rand.Uint64())
	admin, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// t.Context() is cancelled before cleanups run, so the drop needs its own
		// bounded context; DROP DATABASE checkpoints and can be slow on a loaded host.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := admin.Exec(ctx, `DROP DATABASE IF EXISTS `+pq(database)+` WITH (FORCE)`); err != nil {
			t.Errorf("drop database %s: %v", database, err)
		}
		if err := admin.Close(ctx); err != nil {
			t.Errorf("close admin connection: %v", err)
		}
	})
	if _, err := admin.Exec(t.Context(), `CREATE DATABASE `+pq(database)); err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + database
	// A dbname query option overrides the path, and callers drop schemas.
	if config, err := pgx.ParseConfig(u.String()); err != nil || config.Database != database {
		t.Fatalf("HIKYO_TEST_POSTGRES_DSN must name its database only in the path (%v)", err)
	}
	return u.String()
}

// stepWorkerClock advances an adapter worker's fake clock by d without leaving
// it behind the wall clock. Service calls stamp new outbox jobs with the wall
// clock, so a fake clock that lags it on a slow runner sees a just-published job
// as not yet due, and a drain stops before converging it. It never moves the
// clock back, so deliberate jumps (past a lease, a backoff) are kept.
func stepWorkerClock(clock time.Time, d time.Duration) time.Time {
	if now := time.Now().UTC(); now.After(clock) {
		clock = now
	}
	return clock.Add(d)
}

// pq quotes an identifier defensively.
func pq(ident string) string { return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"` }

// forEngines runs a probe body on sqlite (always) and on postgres (via
// HIKYO_TEST_POSTGRES_DSN; CI-fatal when unset, local-skip otherwise — the skip
// semantics live in postgresTestDSN). The two legs are subtests, so a collapsed
// TestX matched by the CI planner's ^TestX$ pattern still executes both.
//
// A top-level test runs in parallel with other tests, so it must not call
// t.Parallel itself. One that depends on process-wide state or on a short wait
// calls forEnginesSequential instead: docs/development/ci.md has the rules.
// Subtests keep their order, because code after one may read what it did; when
// that is safe, their top-level test calls t.Parallel.
func forEngines(t *testing.T, run func(t *testing.T, db *store.DB)) {
	t.Helper()
	parallelTopLevel(t)
	forEnginesSequential(t, run)
}

func forEnginesSequential(t *testing.T, run func(t *testing.T, db *store.DB)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { run(t, seededDB(t, openSQLite)) })
	t.Run("postgres", func(t *testing.T) { run(t, seededDB(t, openPostgres)) })
}

// forDistinctEngines is forEngines for bodies that call restoreIsolationFixture:
// a restore reopens the private custody that only a distinct installation has.
func forDistinctEngines(t *testing.T, run func(t *testing.T, db *store.DB)) {
	t.Helper()
	parallelTopLevel(t)
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			run(t, seededDB(t, openDistinct(engine)))
		})
	}
}

func parallelTopLevel(t *testing.T) {
	if !strings.Contains(t.Name(), "/") {
		t.Parallel()
	}
}

func seededDB(t *testing.T, open func(*testing.T) *store.DB) *store.DB {
	t.Helper()
	db := open(t)
	for _, stmt := range fixtureSQL {
		execRaw(t, db, stmt)
	}
	seedOrigins(t, db)
	seedValues(t, db)
	return db
}

// seedValues writes one real value into (project A1, environment A1) through
// the SERVICE, because a value is a sealed envelope bound to its own row: raw
// SQL could produce the bytes but not a ciphertext anything could open, and a
// probe whose source cell cannot be read proves nothing about authorization.
//
// It is the one fixture step that cannot be a statement, and it uses the
// custodian rather than alice for the same reason the custodian exists.
func seedValues(t *testing.T, db *store.DB) {
	t.Helper()
	if _, err := valueSvc(t, db).Set(t.Context(), service.LocalPrincipal(custodian),
		scopeEnv(orgA, prjA1, envA1), "SHARED_KEY", "seeded-value", nil); err != nil {
		t.Fatalf("seed value: %v", err)
	}
}

// assertUniformNotFound is the shared uniformity helper (invariant 3): the
// probe outcome must be indistinguishable — same sentinel, same rendered
// message — from a genuinely missing object.
func assertUniformNotFound(t *testing.T, probe, missing error) {
	t.Helper()
	if !errors.Is(probe, domain.ErrNotFound) {
		t.Fatalf("probe outcome = %v, want the uniform nonexistent response", probe)
	}
	if !errors.Is(missing, domain.ErrNotFound) {
		t.Fatalf("genuinely-missing outcome = %v, want domain.ErrNotFound", missing)
	}
	if probe.Error() != missing.Error() {
		t.Fatalf("response shapes differ:\n  probe:   %q\n  missing: %q", probe.Error(), missing.Error())
	}
}

func services(t *testing.T, db *store.DB) (*service.Orgs, *service.Projects, *service.Environments) {
	// Environments carries a keyring now: creating one MATERIALIZES its
	// revision 1 (#51), and a materialization seals what it publishes.
	return &service.Orgs{DB: db}, &service.Projects{DB: db}, &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
}

// folderSvc is the fourth hierarchy service; it is separate from services()
// only so the existing three-value call sites stay untouched.
func folderSvc(db *store.DB) *service.Folders { return &service.Folders{DB: db} }

// keySvc carries a keyring because a SEMANTIC schema change fans out and
// materializes every environment in the project (#51).
func keySvc(t *testing.T, db *store.DB) *service.Keys {
	return &service.Keys{DB: db, Keyring: probeKeyring(t, db)}
}

// valueSvc is the value surface (#50). The keyring is cached per datastore:
// the hierarchy is minted ONCE per store under one root, so a second loader
// with a fresh root is refused — correctly.
var (
	probeKeyringMu       sync.Mutex
	probeKeyringRegistry = map[*store.DB]probeKeyringRegistration{}
)

type probeKeyringRegistration struct {
	keyring *crypto.Keyring
	// root retains a clone so tests exercising master/root rotation can
	// re-supply it (LoadKeyring zeroes the original).
	root []byte
}

func registerKeyring(t *testing.T, db *store.DB, kr *crypto.Keyring, root []byte) {
	t.Helper()
	if err := validateProbeKeyringRegistration(db, kr, root); err != nil {
		t.Fatal(err)
	}
	probeKeyringMu.Lock()
	defer probeKeyringMu.Unlock()
	if _, exists := probeKeyringRegistry[db]; exists {
		t.Fatal("register probe keyring: datastore already registered")
	}
	probeKeyringRegistry[db] = probeKeyringRegistration{keyring: kr, root: bytes.Clone(root)}
	t.Cleanup(func() {
		probeKeyringMu.Lock()
		defer probeKeyringMu.Unlock()
		crypto.Zero(probeKeyringRegistry[db].root)
		delete(probeKeyringRegistry, db)
	})
}

func validateProbeKeyringRegistration(db *store.DB, kr *crypto.Keyring, root []byte) error {
	if db == nil {
		return errors.New("probe keyring registration: datastore is nil")
	}
	if kr == nil {
		return errors.New("probe keyring registration: keyring is nil")
	}
	if len(root) != crypto.KeySize {
		return errors.New("probe keyring registration: root has invalid length")
	}
	return nil
}

func loadAndRegisterKeyring(t *testing.T, db *store.DB, root []byte) *crypto.Keyring {
	t.Helper()
	retainedRoot := bytes.Clone(root)
	defer crypto.Zero(retainedRoot)
	kr, err := crypto.LoadKeyring(t.Context(), &keyring.Store{DB: db}, root)
	if err != nil {
		t.Fatal(err)
	}
	registerKeyring(t, db, kr, retainedRoot)
	return kr
}

// probeRootSource is a service.RootKeySource over a probe keyring's retained
// root, for the rotations that re-read the root from its source. Next returns
// the configured new root (set by a root-rotation test), or a generated one.
type probeRootSource struct {
	db   *store.DB
	next []byte // the new root a root-rotation test installs
}

func (s probeRootSource) Current(context.Context) ([]byte, error) {
	probeKeyringMu.Lock()
	defer probeKeyringMu.Unlock()
	registration, ok := probeKeyringRegistry[s.db]
	if !ok {
		return nil, errors.New("probe root source: datastore has no registered keyring")
	}
	if err := validateProbeKeyringRegistration(s.db, registration.keyring, registration.root); err != nil {
		return nil, err
	}
	return bytes.Clone(registration.root), nil
}

func TestProbeKeyringRegistrationEvictsOnCleanup(t *testing.T) {
	db := new(store.DB)
	root := make([]byte, crypto.KeySize)
	kr := new(crypto.Keyring)

	t.Run("registered", func(t *testing.T) {
		registerKeyring(t, db, kr, root)
		if got := probeKeyring(t, db); got != kr {
			t.Fatal("probeKeyring() did not return registered keyring")
		}
		gotRoot, err := (probeRootSource{db: db}).Current(t.Context())
		if err != nil {
			t.Fatalf("Current() error = %v", err)
		}
		if !bytes.Equal(gotRoot, root) {
			t.Fatalf("Current() = %q, want %q", gotRoot, root)
		}
	})

	_, err := (probeRootSource{db: db}).Current(t.Context())
	if err == nil {
		t.Fatal("Current() error = nil after cleanup, want unregistered datastore refusal")
	}
}

func TestProbeKeyringRegistrationRejectsIncompleteState(t *testing.T) {
	db := new(store.DB)
	kr := new(crypto.Keyring)
	root := make([]byte, crypto.KeySize)
	for _, tc := range []struct {
		name string
		db   *store.DB
		kr   *crypto.Keyring
		root []byte
	}{
		{name: "nil datastore", kr: kr, root: root},
		{name: "nil keyring", db: db, root: root},
		{name: "nil root", db: db, kr: kr},
		{name: "short root", db: db, kr: kr, root: root[:crypto.KeySize-1]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateProbeKeyringRegistration(tc.db, tc.kr, tc.root); err == nil {
				t.Fatal("validation error = nil, want incomplete-state refusal")
			}
		})
	}
}

func (s probeRootSource) Next(context.Context) ([]byte, error) {
	if s.next != nil {
		return bytes.Clone(s.next), nil
	}
	return crypto.GenerateRootKey()
}

// mutableRootSource models the operator swapping the primary root source
// between rotation phases: prepare reads next, then install() makes it current
// so verify (which re-reads current) confirms the new root is in place.
type mutableRootSource struct {
	mu      sync.Mutex
	current []byte
	next    []byte
}

func (s *mutableRootSource) Current(context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.current), nil
}

func (s *mutableRootSource) Next(context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.next), nil
}

func (s *mutableRootSource) install() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current = bytes.Clone(s.next)
}

// cloneSvc is the environment surface with the keyring clone-at-creation
// needs. It shares valueSvc's cached keyring for the same reason.
func cloneSvc(t *testing.T, db *store.DB) *service.Environments {
	t.Helper()
	return &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
}

func valueSvc(t *testing.T, db *store.DB) *service.Values {
	t.Helper()
	return &service.Values{DB: db, Keyring: probeKeyring(t, db)}
}

// probeKeyring is the datastore's ONE keyring. The hierarchy is minted once
// per store under one root, so a second loader presenting a fresh root is
// refused — correctly — and every consumer in this package (values, clone,
// the auth service) has to share this one.
func probeKeyring(t *testing.T, db *store.DB) *crypto.Keyring {
	t.Helper()
	probeKeyringMu.Lock()
	registration, ok := probeKeyringRegistry[db]
	probeKeyringMu.Unlock()
	if ok {
		return registration.keyring
	}
	t.Fatal("probe keyring requires the root from actual admitted fixture")
	return nil
}
func keyGroupSvc(t *testing.T, db *store.DB) *service.KeyGroups {
	return &service.KeyGroups{DB: db, Keyring: probeKeyring(t, db)}
}

// Fixture scopes, so a probe reads as "who, addressing what" rather than as a
// struct literal repeated forty times.
func scopeProject(org domain.OrgID, project domain.ProjectID) domain.Scope {
	return domain.Scope{Org: org, Project: project}
}

func scopeEnv(org domain.OrgID, project domain.ProjectID, env domain.EnvID) domain.Scope {
	return domain.Scope{Org: org, Project: project, Env: env}
}

// ctx shorthand for probes that need a context off the test.
func tctx(t *testing.T) context.Context { return t.Context() }

// leaveOneConnection holds every pooled connection a read can use except one,
// until the test ends.
func leaveOneConnection(t *testing.T, db *store.DB) {
	t.Helper()
	if db.Engine() == store.EnginePostgres {
		for range db.PG().Config().MaxConns - 1 {
			conn, err := db.PG().Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Release)
		}
		return
	}
	for range db.ConnectionPoolLimits().ReadOnly - 1 {
		conn, err := db.SQLiteRead().Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
	}
}

// holdRowLock takes a PostgreSQL row lock on one row of table and returns the
// release, which is also registered as cleanup. Nothing happens on SQLite.
func holdRowLock(t *testing.T, db *store.DB, table, id string) func() {
	t.Helper()
	if db.Engine() != store.EnginePostgres {
		return func() {}
	}
	tx, err := db.PG().Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Once: a test may release from a goroutine that its cleanup does not wait for.
	release := sync.OnceFunc(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	t.Cleanup(release)
	if _, err := tx.Exec(t.Context(), "SELECT id FROM "+table+" WHERE id=$1 FOR UPDATE", id); err != nil {
		t.Fatal(err)
	}
	return release
}

// awaitRowUnlocked returns once no other PostgreSQL transaction holds the row:
// the rotation claim skips locked rows, so a sweep before that sees no work.
// When the row is held it calls blocked (if set) before it waits on the lock.
func awaitRowUnlocked(t *testing.T, db *store.DB, table, id string, blocked func()) {
	t.Helper()
	if db.Engine() != store.EnginePostgres {
		return
	}
	lock := func(suffix string) error {
		tx, err := db.PG().Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		var got string
		return tx.QueryRow(t.Context(), "SELECT id FROM "+table+" WHERE id=$1 FOR UPDATE"+suffix, id).Scan(&got)
	}
	err := lock(" NOWAIT")
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
		if blocked != nil {
			blocked()
		}
		err = lock("")
	}
	if err != nil {
		t.Fatal(err)
	}
}
