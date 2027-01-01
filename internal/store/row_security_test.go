package store

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/rowsec"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

// withoutPolicy records why a table with an org_id has no row-level security
// policy. A new table goes to rowsec.Tables and a migration, or here.
var withoutPolicy = map[string][]string{
	"authorization, sign-in or provisioning reads it across orgs, before a proof exists": {
		"access_grants", "developer_credentials", "environments", "grants", "machine_credentials", "org_email_invitations", "projects",
		"registration_policies", "rule_items", "rules", "scim_bindings", "scim_credentials", "scim_group_members",
		"scim_users", "service_accounts",
	},
	"a background worker or an instance-wide check reads it across orgs": {
		"adapter_configure_fences", "adapter_effects", "adapter_ledger", "adapter_outbox", "adapter_route_move_claims",
		"adapter_route_moves", "adapter_target_keys", "adapter_targets", "adapters", "dynamic_effects", "dynamic_leases",
		"dynamic_providers", "network_refusals", "pki_certificates", "pki_profile_bindings", "rotation_effects", "rotation_runs", "rotations",
		"ssh_ca_keys", "ssh_certificates", "ssh_profile_requesters",
	},
	"an authorized operator reads it by id, also when its org is gone": {"incidents"},
	"it holds instance-wide request counters":                          {"mcp_inflight"},
	"a single instance row that supplies the org itself":               {"self_config_binding"},
	"rows without an org share the table, or the instance rotates every key in it": {
		"tier3_keys", "transit_key_versions", "transit_keys",
	},
	"outside the seven tables the owner chose (option C)": {
		"access_policies", "access_policy_approvers", "access_policy_bypassers", "access_requests", "access_votes", "adapter_conflicts",
		"adapter_route_move_keys", "adapter_route_move_targets", "approval_policies", "approval_policy_approvers",
		"approval_policy_bypassers", "approval_requests", "approval_votes", "definitions_plans", "delivery_target_quota_notices",
		"delivery_target_reports", "file_target_keys", "file_targets", "folders", "key_groups", "key_personal_required_environments",
		"key_presence_environments", "personal_value_notices", "project_schema_revisions", "project_storage", "revision_key_changes",
		"revision_pins", "rotation_key_claims", "scanning_dismissals", "scim_attention", "scim_groups", "scim_mappings",
		"secret_value_occurrences", "ssh_cas", "ssh_profiles", "transit_key_callers",
	},
}

func rowSecurityFixture(t *testing.T) (owner, runtime *DB) {
	t.Helper()
	owner = poolReplacementFixture(t, 4, "")
	ownerDSN := owner.PG().Config().ConnString()
	name := fmt.Sprintf("hikyo_rowsec_%x", rand.Uint64())
	quoted := pgx.Identifier{name}.Sanitize()
	if _, err := owner.PG().Exec(t.Context(), "CREATE ROLE "+quoted+" LOGIN PASSWORD 'pw'"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = owner.PG().Exec(context.Background(), "DROP OWNED BY "+quoted)
		_, _ = owner.PG().Exec(context.Background(), "DROP ROLE "+quoted)
	})
	parsed, err := url.Parse(ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = url.UserPassword(name, "pw")
	if err := upgrade.GrantRuntimeRole(t.Context(), upgrade.Config{Engine: "postgres", DSN: ownerDSN}, upgrade.RuntimeRole{DSN: parsed.String(), AccessDays: 90, SecurityDays: 365, AccessTypes: "[]"}); err != nil {
		t.Fatal(err)
	}
	// One connection: a scope that outlived its transaction would reach the next one.
	runtime, err = Open(t.Context(), Config{Engine: EnginePostgres, DSN: parsed.String(), PostgresPoolMax: 1}, owner.admission)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	return owner, runtime
}

const insertAudit = `INSERT INTO audit_tenant_events (id,type,schema_version,occurred_at,occurred_asserted,recorded_at,actor_class,scope_class,org_id,outcome,origin,payload)
 VALUES ($1,'secret.fetched',1,now(),false,now(),'system','org',$2,'success','system','{}')`

// A new table with an org_id needs a policy or a recorded reason, and the seven
// policies keep the reviewed form.
func TestEveryOrgTableHasAPolicyOrAReason(t *testing.T) {
	t.Parallel()
	db := poolReplacementFixture(t, 2, "")
	rows, err := db.PG().Query(t.Context(), `SELECT c.relname, c.relrowsecurity, c.relforcerowsecurity,
 (SELECT count(*) FROM pg_policy p WHERE p.polrelid = c.oid),
 coalesce((SELECT string_agg(pg_get_expr(p.polqual, p.polrelid) || CASE WHEN p.polpermissive AND p.polcmd = '*' AND p.polroles = '{0}' AND p.polwithcheck IS NULL THEN '' ELSE ' altered' END, ';') FROM pg_policy p WHERE p.polrelid = c.oid), '')
 FROM pg_class c WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p')
 AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'org_id' AND NOT a.attisdropped)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	reasons := map[string]string{}
	for reason, tables := range withoutPolicy {
		for _, table := range tables {
			if reasons[table] != "" || slices.Contains(rowsec.Tables, table) {
				t.Errorf("%s is listed twice", table)
			}
			reasons[table] = reason
		}
	}
	seen := 0
	for rows.Next() {
		var name, expression string
		var enabled, forced bool
		var policies int
		if err := rows.Scan(&name, &enabled, &forced, &policies, &expression); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(rowsec.Tables, name) {
			seen++
			if !enabled || forced || policies != 1 || strings.Join(strings.Fields(expression), " ") != policyExpression {
				t.Errorf("%s: enabled=%t forced=%t policies=%d expression=%s", name, enabled, forced, policies, expression)
			}
			continue
		}
		if enabled || policies != 0 {
			t.Errorf("%s has row-level security but is not in rowsec.Tables, so no statement would set its org", name)
		} else if reasons[name] == "" {
			t.Errorf("table %s has an org_id but neither a row-level security policy nor a reason in withoutPolicy", name)
		}
		delete(reasons, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen != len(rowsec.Tables) || len(reasons) != 0 {
		t.Errorf("found %d of %d protected tables; stale reasons: %v", seen, len(rowsec.Tables), reasons)
	}
}

// Every query that may see all rows is one a reviewer already accepted without
// an org filter, with its text pinned.
func TestAllRowsQueriesAreReviewed(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../isolation/testdata/annotated_queries.json")
	if err != nil {
		t.Fatal(err)
	}
	var annotated []struct{ Engine, Name, Annotation, Hash string }
	if err := json.Unmarshal(raw, &annotated, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatal(err)
	}
	reviewed := map[string]bool{}
	for _, query := range annotated {
		reviewed[query.Name] = reviewed[query.Name] || query.Engine == "postgres" && query.Hash != "" && query.Annotation != ""
	}
	for name := range rowsec.AllRows {
		if !reviewed[name] {
			t.Errorf("%s may see every org's rows but is not in annotated_queries.json", name)
		}
	}
}

// The database itself hides another org's rows from the server's login when a
// statement forgets its filter, and refuses to write them.
func TestRowSecurityStopsAMissingOrgFilter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, runtime := rowSecurityFixture(t)
	for _, org := range []string{"org_a", "org_b"} {
		if _, err := owner.PG().Exec(ctx, "INSERT INTO orgs (id,name,active,metadata,created_at) VALUES ($1,$1,true,'{}',now())", org); err != nil {
			t.Fatal(err)
		}
		for i := range 3 {
			if _, err := owner.PG().Exec(ctx, insertAudit, fmt.Sprintf("evt_%s_%d", org, i), org); err != nil {
				t.Fatal(err)
			}
		}
	}
	const unfiltered = "SELECT count(*), count(DISTINCT org_id) FROM audit_tenant_events"
	begin := func(db *DB) *PostgresTransaction {
		t.Helper()
		tx, err := db.BeginPostgres(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		// An open transaction would block the pool's Close after a failure.
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	count := func(ctx context.Context, tx *PostgresTransaction) (events, orgs int, err error) {
		err = tx.QueryRow(ctx, unfiltered).Scan(&events, &orgs)
		return events, orgs, err
	}
	inA := rowsec.InOrg(ctx, "org_a")

	tx := begin(runtime)
	if events, orgs, err := count(inA, tx); err != nil || events != 3 || orgs != 1 {
		t.Fatalf("org A sees %d events of %d orgs: %v", events, orgs, err)
	}
	if events, orgs, err := count(rowsec.InOrg(ctx, "org_b"), tx); err != nil || events != 3 || orgs != 1 {
		t.Fatalf("after a switch, org B sees %d events of %d orgs: %v", events, orgs, err)
	}
	// Forgetting the org is an error, not an empty answer.
	if _, _, err := count(ctx, tx); err == nil || !strings.Contains(err.Error(), "without an org") {
		t.Fatalf("statement without an org: %v", err)
	}
	if _, err := tx.Query(ctx, unfiltered); err == nil {
		t.Fatal("Query without an org ran")
	}
	batch := &pgx.Batch{}
	batch.Queue(insertAudit, "evt_batch", "org_a")
	if err := tx.SendBatch(ctx, batch).Close(); err == nil {
		t.Fatal("batch without an org ran")
	}
	if err := tx.SendBatch(inA, batch).Close(); err != nil {
		t.Fatal(err)
	}
	// The deferred trigger that numbers the event runs at commit, as the owner.
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var numbered bool
	if err := owner.PG().QueryRow(ctx, "SELECT commit_seq IS NOT NULL FROM audit_tenant_events WHERE id = 'evt_batch'").Scan(&numbered); err != nil || !numbered {
		t.Fatalf("event has no commit order: %t %v", numbered, err)
	}

	// The scope ended with its transaction: this is the same connection.
	var events int
	if err := runtime.PG().QueryRow(ctx, "SELECT count(*) FROM audit_tenant_events").Scan(&events); err != nil || events != 0 {
		t.Fatalf("a connection without a scope sees %d events: %v", events, err)
	}
	tx = begin(runtime)
	if _, err := tx.Exec(inA, insertAudit, "evt_foreign", "org_b"); err == nil || !strings.Contains(err.Error(), "row-level security policy") {
		t.Fatalf("org A wrote an event of org B: %v", err)
	}
	_ = tx.Rollback(ctx)

	// A pinned query sees every org, and the next statement is back in its own.
	tx = begin(runtime)
	if _, err := pggen.New(tx).SumValuePayloadByProject(ctx); err != nil {
		t.Fatal(err)
	}
	if tx.scope != rowsec.Every {
		t.Fatalf("pinned query ran in scope %+v", tx.scope)
	}
	if events, orgs, err := count(inA, tx); err != nil || events != 4 || orgs != 1 {
		t.Fatalf("after a pinned query, org A sees %d events of %d orgs: %v", events, orgs, err)
	}
	_ = tx.Rollback(ctx)

	// The owner is not bound, and gets no new failures.
	tx = begin(owner)
	if tx.bound {
		t.Fatal("policies bind the owner")
	}
	_ = tx.Rollback(ctx)
}

// tripsTx counts the client's sends.
type tripsTx struct {
	pgx.Tx
	trips *int
}

func (c tripsTx) Exec(ctx context.Context, q string, args ...any) (pgconn.CommandTag, error) {
	*c.trips++
	return c.Tx.Exec(ctx, q, args...)
}

func (c tripsTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	*c.trips++
	return c.Tx.SendBatch(ctx, b)
}

// A refusal for an existing foreign scope is recorded in the tenant trail, one for a
// missing scope in the instance trail. Setting the org must not cost the first an
// extra round trip, which would tell a caller that the scope exists.
func TestRowSecurityKeepsDenialRoundTripsEqual(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, runtime := rowSecurityFixture(t)
	if _, err := owner.PG().Exec(ctx, "INSERT INTO orgs (id,name,active,metadata,created_at) VALUES ('org_a','org_a',true,'{}',now())"); err != nil {
		t.Fatal(err)
	}
	tx, err := runtime.BeginPostgres(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	trips := 0
	tx.tx = tripsTx{tx.tx, &trips}
	if _, err := tx.Exec(ctx, auditProbe, "evt_missing"); err != nil {
		t.Fatal(err)
	}
	missing := trips
	trips = 0
	batch := &pgx.Batch{}
	batch.Queue(insertAudit, "evt_foreign", "org_a")
	if err := tx.SendBatch(rowsec.InOrg(ctx, "org_a"), batch).Close(); err != nil {
		t.Fatal(err)
	}
	if !tx.bound || trips != missing {
		t.Fatalf("bound=%t: a tenant denial takes %d round trips, an instance denial %d", tx.bound, trips, missing)
	}
	// The scope the batch set is known to the transaction, and a failing row is reported.
	if tx.scope != (rowsec.Scope{Org: "org_a"}) {
		t.Fatalf("scope after the batch = %+v", tx.scope)
	}
	batch = &pgx.Batch{}
	batch.Queue(insertAudit, "evt_other", "org_a")
	if err := tx.SendBatch(rowsec.InOrg(ctx, "org_b"), batch).Close(); err == nil || !strings.Contains(err.Error(), "row-level security policy") {
		t.Fatalf("a batch wrote another org's event: %v", err)
	}
}

// A backup taken with the server's login holds every org's rows, or fails.
func TestBackupUnderRowSecurityIsComplete(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, runtime := rowSecurityFixture(t)
	for _, org := range []string{"org_a", "org_b"} {
		if _, err := owner.PG().Exec(ctx, "INSERT INTO orgs (id,name,active,metadata,created_at) VALUES ($1,$1,true,'{}',now())", org); err != nil {
			t.Fatal(err)
		}
		if _, err := owner.PG().Exec(ctx, insertAudit, "evt_"+org, org); err != nil {
			t.Fatal(err)
		}
	}
	for name, db := range map[string]*DB{"owner": owner, "runtime": runtime} {
		var archive bytes.Buffer
		if _, err := Export(ctx, db, &archive, t.TempDir()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		found := false
		for reader := tar.NewReader(&archive); ; {
			header, err := reader.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if header.Name != pgMemberPrefix+"audit_tenant_events" {
				continue
			}
			found = true
			content, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(content, []byte("evt_org_a")) || !bytes.Contains(content, []byte("evt_org_b")) {
				t.Fatalf("%s: the archive misses events: %s", name, content)
			}
		}
		if !found {
			t.Fatalf("%s: no audit member in the archive", name)
		}
	}
	const recreate = "DROP POLICY hikyo_org ON keys; CREATE POLICY hikyo_org ON keys "
	const using = " USING (" + policyExpression + ")"
	for _, change := range [][2]string{
		{"ALTER TABLE orgs ENABLE ROW LEVEL SECURITY", "ALTER TABLE orgs DISABLE ROW LEVEL SECURITY"},
		{"ALTER TABLE keys DISABLE ROW LEVEL SECURITY", "ALTER TABLE keys ENABLE ROW LEVEL SECURITY"},
		{"CREATE POLICY extra ON keys AS RESTRICTIVE USING (false)", "DROP POLICY extra ON keys"},
		{"ALTER POLICY hikyo_org ON keys USING (org_id = 'nobody')", recreate + using},
		{recreate + "AS RESTRICTIVE" + using, recreate + using},
		{recreate + "FOR UPDATE" + using, recreate + using},
		{recreate + "TO pg_monitor" + using, recreate + using},
	} {
		if _, err := owner.PG().Exec(ctx, change[0]); err != nil {
			t.Fatal(err)
		}
		tx, err := runtime.PG().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := showEveryRow(ctx, tx); err == nil || !strings.Contains(err.Error(), "could miss rows") {
			t.Fatalf("%s: backup continued: %v", change[0], err)
		}
		_ = tx.Rollback(ctx)
		if _, err := owner.PG().Exec(ctx, change[1]); err != nil {
			t.Fatal(err)
		}
		restored, err := runtime.PG().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = restored.Rollback(context.Background()) })
		if _, err := showEveryRow(ctx, restored); err != nil {
			t.Fatalf("%s: %v", change[1], err)
		}
		_ = restored.Rollback(ctx)
	}
}

// hookWriter calls hook at the first write: the export snapshot exists then, and no table is copied yet.
type hookWriter struct {
	io.Writer
	hook func()
}

func (h *hookWriter) Write(p []byte) (int, error) {
	if h.hook != nil {
		h.hook()
		h.hook = nil
	}
	return h.Writer.Write(p)
}

// Nobody can hide rows from a backup that runs with the server's login.
func TestBackupHoldsThePolicies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, runtime := rowSecurityFixture(t)
	const alter = "ALTER POLICY hikyo_org ON keys USING (false)"
	for _, change := range []string{alter, "ALTER TABLE orgs ENABLE ROW LEVEL SECURITY", "ALTER TABLE orgs RENAME TO orgs_old"} {
		var changed error
		ran := false
		if _, err := Export(ctx, runtime, &hookWriter{Writer: io.Discard, hook: func() {
			ran = true
			_, changed = owner.PG().Exec(ctx, "SET LOCAL lock_timeout = '200ms'; "+change)
		}}, t.TempDir()); err != nil {
			t.Fatal(err)
		}
		if !ran || changed == nil || !strings.Contains(changed.Error(), "lock timeout") {
			t.Fatalf("ran=%t: %s succeeded during the backup: %v", ran, change, changed)
		}
	}

	// A change that commits while the export waits for the lock is seen by its checks,
	// because the snapshot does not exist yet.
	duringLock := func(change, undo, want string) {
		t.Helper()
		// On a slow machine the export can give up waiting before the commit.
		for range 5 {
			if _, err := owner.PG().Exec(ctx, undo); err != nil {
				t.Fatal(err)
			}
			tx, err := owner.PG().Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			if _, err := tx.Exec(ctx, "LOCK TABLE keys IN ACCESS EXCLUSIVE MODE; "+change); err != nil {
				t.Fatal(err)
			}
			result, work := make(chan error, 1), t.TempDir()
			go func() { _, err := Export(ctx, runtime, io.Discard, work); result <- err }()
			for waiting := false; !waiting && len(result) == 0; time.Sleep(time.Millisecond) {
				if err := owner.PG().QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted AND relation = 'keys'::regclass)").Scan(&waiting); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			err = <-result
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
				continue
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("export after %s: %v", change, err)
			}
			return
		}
		t.Fatal("the export gave up waiting for the lock five times")
	}
	duringLock("CREATE TABLE late (id TEXT); GRANT SELECT ON late TO PUBLIC", "DROP TABLE IF EXISTS late", "tables changed")
	duringLock(alter, "DROP TABLE IF EXISTS late", "could miss rows")
	if _, err := owner.PG().Exec(ctx, "ALTER POLICY hikyo_org ON keys USING ("+policyExpression+")"); err != nil {
		t.Fatal(err)
	}

	// An answer from before the login was bound does not skip the lock unnoticed.
	runtime.rowSecurity.Store(runtime.PG().Config().ConnConfig.User, false)
	if _, err := Export(ctx, runtime, io.Discard, t.TempDir()); err == nil || !strings.Contains(err.Error(), "tables changed") {
		t.Fatalf("export without the lock: %v", err)
	}

	// The next run asks again, and outlasts a lock that is held longer than one wait.
	tx, err := owner.PG().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, "LOCK TABLE orgs IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	result, work := make(chan error, 1), t.TempDir()
	go func() { _, err := Export(ctx, runtime, io.Discard, work); result <- err }()
	for _, want := range []bool{true, false} { // It waits, then gives up once.
		for waiting := !want; waiting != want && len(result) == 0; time.Sleep(time.Millisecond) {
			if err := owner.PG().QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted AND relation = 'orgs'::regclass)").Scan(&waiting); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatalf("export after a held lock: %v", err)
	}
}

// A page read must cost the same with the policy, for custom and generic plans.
// The obvious OR form of the policy read the org's whole trail.
func TestRowSecurityKeepsPagePlans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, runtime := rowSecurityFixture(t)
	const rows = 40_000
	pages := map[string]string{
		"audit_tenant_events": "org_id = $1 AND seq > 100 AND recorded_at >= now() - interval '1 day' AND recorded_at <= now() ORDER BY seq",
		"keys":                "org_id = $1 AND project_id = 'prj' AND name > 'a' ORDER BY name",
		"pending_changes":     "org_id = $1 AND project_id = 'prj' AND environment_id = 'env' ORDER BY key_id",
		"personal_values":     "org_id = $1 AND project_id = 'prj' AND environment_id = 'env' ORDER BY key_id",
		"snapshot_entries":    "org_id = $1 AND snapshot_id = 'snp_1' ORDER BY key_id",
		"snapshots":           "org_id = $1 AND project_id = 'prj' AND environment_id = 'env' ORDER BY revision DESC",
		"value_entries":       "org_id = $1 AND project_id = 'prj' AND environment_id = 'env' ORDER BY key_id",
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := owner.PG().Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var user string
	if err := runtime.PG().QueryRow(ctx, "SELECT quote_ident(current_user)").Scan(&user); err != nil {
		t.Fatal(err)
	}
	for _, table := range rowsec.Tables {
		// Copies keep the columns and indexes without the foreign keys and checks. Many small
		// orgs make a skipped org condition visible; entries are paged by snapshot, so their
		// snapshots must be a small part of a large org instead.
		var columns, values string
		if err := owner.PG().QueryRow(ctx, `SELECT string_agg(quote_ident(attname), ',' ORDER BY attnum), string_agg(CASE
 WHEN attname = 'org_id' THEN CASE WHEN attrelid = 'snapshot_entries'::regclass THEN '''org_'' || i % 4' ELSE '''org_'' || i % 40' END WHEN attname = 'project_id' THEN '''prj''' WHEN attname IN ('environment_id', 'env_id') THEN '''env'''
 WHEN attname = 'snapshot_id' THEN '''snp_'' || i % 40' WHEN atttypid = 'text'::regtype THEN 'md5(i::text || ' || attnum || ')'
 WHEN atttypid IN ('bigint'::regtype, 'integer'::regtype) THEN 'i' WHEN atttypid = 'boolean'::regtype THEN 'true'
 WHEN atttypid = 'timestamptz'::regtype THEN 'now()' WHEN atttypid = 'bytea'::regtype THEN '''\x00'''::text ELSE 'NULL' END, ',' ORDER BY attnum)
 FROM pg_attribute WHERE attrelid = $1::regclass AND attnum > 0 AND NOT attisdropped`, table).Scan(&columns, &values); err != nil {
			t.Fatal(err)
		}
		for _, form := range []string{"plain", "policy", "or"} {
			probe := "probe_" + form + "_" + table
			exec(fmt.Sprintf("CREATE TABLE %s (LIKE %s INCLUDING INDEXES)", probe, table))
			exec(fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM generate_series(1, %d) i", probe, columns, values, rows))
			exec("GRANT SELECT ON " + probe + " TO " + user)
			if form != "plain" {
				exec("ALTER TABLE " + probe + " ENABLE ROW LEVEL SECURITY")
			}
			if form == "or" {
				exec("CREATE POLICY p ON " + probe + " USING (current_setting('hikyo.mode', true) = 'bypass' OR org_id = NULLIF(current_setting('hikyo.org', true), ''))")
			}
			if form == "policy" {
				exec(fmt.Sprintf("DO $do$ BEGIN EXECUTE (SELECT 'CREATE POLICY p ON %s USING (' || pg_get_expr(polqual, polrelid) || ')' FROM pg_policy WHERE polrelid = '%s'::regclass); END $do$", probe, table))
			}
			exec("VACUUM ANALYZE " + probe)
		}
		worst := 0
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			buffers := map[string]int{}
			for _, form := range []string{"plain", "policy", "or"} {
				tx, err := runtime.PG().Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
				name := "page_" + form
				for _, statement := range []string{
					"SET LOCAL plan_cache_mode = " + mode, "SELECT set_config('hikyo.org', 'org_1', true)",
					fmt.Sprintf("PREPARE %s(text) AS SELECT * FROM probe_%s_%s WHERE %s LIMIT 50", name, form, table, pages[table]),
				} {
					if _, err := tx.Exec(ctx, statement); err != nil {
						t.Fatalf("%s: %v", statement, err)
					}
				}
				var plan []struct {
					Plan struct {
						Hit  int     `json:"Shared Hit Blocks"`
						Read int     `json:"Shared Read Blocks"`
						Rows float64 `json:"Actual Rows"`
					}
				}
				if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, TIMING OFF, FORMAT JSON) EXECUTE "+name+"('org_1')").Scan(&plan); err != nil {
					t.Fatal(err)
				}
				if plan[0].Plan.Rows != 50 {
					t.Fatalf("%s %s %s: page has %v rows", table, form, mode, plan[0].Plan.Rows)
				}
				buffers[form] = plan[0].Plan.Hit + plan[0].Plan.Read
				_, _ = tx.Exec(ctx, "DEALLOCATE "+name)
				_ = tx.Rollback(ctx)
			}
			t.Logf("%s %s: %d buffers without the policy, %d with, %d in the OR form", table, mode, buffers["plain"], buffers["policy"], buffers["or"])
			worst = max(worst, buffers["or"]-buffers["plain"])
			if buffers["policy"] > buffers["plain"]+20 {
				t.Errorf("%s %s: the policy raises a page from %d to %d buffers", table, mode, buffers["plain"], buffers["policy"])
			}
		}
		if worst <= 20 {
			t.Errorf("%s: the OR form costs only %d more buffers, so this data cannot show a bad policy", table, worst)
		}
	}
}
