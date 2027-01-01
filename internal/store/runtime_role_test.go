package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

const auditProbe = `INSERT INTO public.audit_instance_events (id,type,schema_version,occurred_at,occurred_asserted,recorded_at,actor_class,outcome,origin,payload)
 VALUES ($1,'auth.login',1,now(),false,now(),'system','success','system','{}')`

// The server's own role appends and prunes audit rows, and PostgreSQL refuses it
// everything that would change the schema or the trail (database-role-split ADR).
func TestRuntimeRoleCannotChangeSchemaOrAudit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner := poolReplacementFixture(t, 4, "")
	admission := owner.admission
	ownerDSN := owner.PG().Config().ConnString()
	name := fmt.Sprintf("hikyo_runtime_%x", rand.Uint64())
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := owner.PG().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	quoted := pgx.Identifier{name}.Sanitize()
	exec("CREATE ROLE " + quoted + " LOGIN PASSWORD 'pw'")
	t.Cleanup(func() {
		_, _ = owner.PG().Exec(context.Background(), "DROP OWNED BY "+quoted)
		_, _ = owner.PG().Exec(context.Background(), "DROP ROLE "+quoted)
	})
	parsed, err := url.Parse(ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = url.UserPassword(name, "pw")
	role := upgrade.RuntimeRole{DSN: parsed.String(), AccessDays: 90, SecurityDays: 365, AccessTypes: `["secret.fetched"]`}
	gate := upgrade.Config{Engine: "postgres", DSN: ownerDSN}

	// Rights the split would leave in place are refused, and nothing is granted.
	if err := upgrade.GrantRuntimeRole(ctx, gate, upgrade.RuntimeRole{DSN: ownerDSN, AccessDays: 90, SecurityDays: 365, AccessTypes: "[]"}); err == nil || !strings.Contains(err.Error(), "another role") {
		t.Fatalf("owner accepted as the server role: %v", err)
	}
	for attribute, undo := range map[string]string{"BYPASSRLS": "NOBYPASSRLS", "CREATEROLE": "NOCREATEROLE"} {
		exec("ALTER ROLE " + quoted + " " + attribute)
		if err := upgrade.GrantRuntimeRole(ctx, gate, role); err == nil || !strings.Contains(err.Error(), attribute) {
			t.Fatalf("role with %s accepted: %v", attribute, err)
		}
		exec("ALTER ROLE " + quoted + " " + undo)
	}
	exec("GRANT pg_write_all_data TO " + quoted)
	if err := upgrade.GrantRuntimeRole(ctx, gate, role); err == nil || !strings.Contains(err.Error(), "membership") {
		t.Fatalf("role with a membership accepted: %v", err)
	}
	exec("REVOKE pg_write_all_data FROM " + quoted)
	exec("GRANT SET ON PARAMETER session_replication_role TO " + quoted)
	if err := upgrade.GrantRuntimeRole(ctx, gate, role); err == nil || !strings.Contains(err.Error(), "session_replication_role") {
		t.Fatalf("role that can skip triggers accepted: %v", err)
	}
	exec("REVOKE SET ON PARAMETER session_replication_role FROM " + quoted)

	// A DSN that switches role would leave the real login unchecked, one SET ROLE NONE away.
	parsedOwner, err := url.Parse(ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	query := parsedOwner.Query()
	query.Set("role", name)
	parsedOwner.RawQuery = query.Encode()
	if err := upgrade.GrantRuntimeRole(ctx, gate, upgrade.RuntimeRole{DSN: parsedOwner.String(), AccessDays: 90, SecurityDays: 365, AccessTypes: "[]"}); err == nil || !strings.Contains(err.Error(), "switch") {
		t.Fatalf("DSN that switches role accepted: %v", err)
	}

	// A grant made by a third role outlives the owner's REVOKE, so it is refused.
	granter := pgx.Identifier{name + "_granter"}.Sanitize()
	exec("CREATE ROLE " + granter)
	t.Cleanup(func() {
		_, _ = owner.PG().Exec(context.Background(), "DROP OWNED BY "+granter+" CASCADE")
		_, _ = owner.PG().Exec(context.Background(), "DROP ROLE "+granter)
	})
	for _, right := range []string{"UPDATE (payload) ON audit_tenant_events", "UPDATE (maintenance) ON upgrade_control",
		"TRIGGER ON audit_instance_events", "UPDATE ON SEQUENCE audit_instance_commit_seq", "EXECUTE ON FUNCTION assign_audit_instance_commit_seq()"} {
		exec("GRANT " + right + " TO " + granter + " WITH GRANT OPTION")
		exec("SET ROLE " + granter + "; GRANT " + right + " TO " + quoted + "; RESET ROLE")
		if err := upgrade.GrantRuntimeRole(ctx, gate, role); err == nil || !strings.Contains(err.Error(), "other than the owner granted") {
			t.Fatalf("role with %s accepted: %v", right, err)
		}
		exec("REVOKE " + right + " FROM " + granter + " CASCADE")
	}

	// Without the owner's rights HIKYO_DB cannot revoke anything, and PostgreSQL only warns.
	exec("ALTER ROLE " + granter + " LOGIN PASSWORD 'pw'")
	exec("GRANT ALL ON ALL TABLES IN SCHEMA public TO " + granter)
	exec("GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO " + granter)
	exec("GRANT ALL ON ALL FUNCTIONS IN SCHEMA public TO " + granter)
	parsed.User = url.UserPassword(name+"_granter", "pw")
	if err := upgrade.GrantRuntimeRole(ctx, upgrade.Config{Engine: "postgres", DSN: parsed.String()}, role); err == nil || !strings.Contains(err.Error(), "HIKYO_DB to own") {
		t.Fatalf("HIKYO_DB without the owner's rights accepted: %v", err)
	}

	// Repeating it repairs rights that were added by hand.
	if err := upgrade.GrantRuntimeRole(ctx, gate, role); err != nil {
		t.Fatal(err)
	}
	exec("GRANT ALL ON audit_tenant_events, audit_prune_floor TO " + quoted)
	if err := upgrade.GrantRuntimeRole(ctx, gate, role); err != nil {
		t.Fatal(err)
	}

	prune := pggen.PruneInstanceAuditRetentionParams{Unit: "probe", AccessTypes: "[]", AccessCutoffTime: pgtype.Timestamptz{Time: time.Unix(0, 0), Valid: true}, SecurityCutoffTime: pgtype.Timestamptz{Time: time.Unix(0, 0), Valid: true}}
	db, err := Open(ctx, Config{Engine: EnginePostgres, DSN: role.DSN, PostgresPoolMax: 1}, admission)
	if err != nil {
		t.Fatalf("restricted role cannot serve: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	run := func(statement string, args ...any) error {
		_, err := db.PG().Exec(ctx, statement, args...)
		return err
	}
	if err := run(auditProbe, "probe"); err != nil {
		t.Fatalf("audited write: %v", err)
	}
	var ordered bool
	if err := db.PG().QueryRow(ctx, "SELECT commit_seq IS NOT NULL FROM audit_instance_events WHERE id='probe'").Scan(&ordered); err != nil || !ordered {
		t.Fatalf("audit row has no commit order: %v", err)
	}
	// The server records and raises the protocol floor of a webhook origin. It cannot lower one.
	floors := NewAdapterRuntime(db, nil)
	for _, protocol := range []int{2, 3} {
		if err := raiseWebhookProtocolFloor(t, floors, "https://recv.example", protocol); err != nil {
			t.Fatalf("protocol floor %d: %v", protocol, err)
		}
	}
	for _, statement := range []string{
		"UPDATE audit_instance_events SET payload='{}'", "UPDATE audit_tenant_events SET commit_seq=NULL",
		"DELETE FROM audit_instance_events", "DELETE FROM audit_tenant_events", "TRUNCATE audit_tenant_events",
		"UPDATE audit_prune_floor SET access_days=1", "DELETE FROM audit_prune_floor",
		"UPDATE upgrade_control SET maintenance=1", "UPDATE upgrade_control SET generation=generation+1", "DELETE FROM upgrade_control",
		"UPDATE encrypted_webhook_protocol_floors SET protocol=2", "UPDATE encrypted_webhook_protocol_floors SET origin='https://gone.example'", "DELETE FROM encrypted_webhook_protocol_floors", "TRUNCATE encrypted_webhook_protocol_floors",
		"BEGIN; LOCK TABLE upgrade_control IN SHARE MODE", "REINDEX TABLE upgrade_control", "TRUNCATE upgrade_control", "UPDATE upgrade_pending SET operation_json='{}'", "DELETE FROM goose_db_version",
		"CREATE TABLE public.x (a int)", "CREATE TEMP TABLE x (a int)", "CREATE SCHEMA x", "DROP TABLE orgs",
		"ALTER TABLE audit_instance_events DISABLE TRIGGER USER", "ALTER TABLE orgs DROP CONSTRAINT orgs_pkey CASCADE",
		"CREATE OR REPLACE FUNCTION public.assign_audit_instance_commit_seq() RETURNS trigger LANGUAGE sql AS 'SELECT 1'",
		"SET session_replication_role = replica", "SELECT setval('audit_instance_commit_seq', 1)",
	} {
		var pgErr *pgconn.PgError
		if err := run(statement); !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Errorf("%s: want insufficient privilege, got %v", statement, err)
		}
	}

	if got, err := floors.WebhookProtocolFloors(ctx); err != nil || !slices.Equal(got, []adapter.ProtocolFloor{{Origin: "https://recv.example", Protocol: 3}}) {
		t.Errorf("protocol floors after the refusals = %+v, %v", got, err)
	}

	// INSERT is there for the admission lock only: a second control row is impossible.
	for statement, code := range map[string]string{
		"INSERT INTO upgrade_control SELECT * FROM upgrade_control":                                                     "23505",
		"INSERT INTO upgrade_control SELECT * FROM upgrade_control ON CONFLICT (singleton) DO UPDATE SET generation=99": "42501",
	} {
		var pgErr *pgconn.PgError
		if err := run(statement); !errors.As(err, &pgErr) || pgErr.Code != code {
			t.Errorf("%s: want SQLSTATE %s, got %v", statement, code, err)
		}
	}

	// Ordinary functions run with the caller's rights, and publishing needs them. Owner-rights ones stay closed.
	var functions string
	if err := db.PG().QueryRow(ctx, `SELECT string_agg(proname, ' ' ORDER BY proname) FROM pg_proc
 WHERE pronamespace = 'public'::regnamespace AND prosecdef = has_function_privilege(oid, 'EXECUTE')`).Scan(&functions); err != nil {
		t.Fatal(err)
	}
	if functions != "prune_instance_audit prune_tenant_audit" {
		t.Errorf("functions with unexpected rights = %q, want only the two prune functions", functions)
	}

	// With EXECUTE, a trigger on the role's own table would run a custom cast as the owner.
	exec("CREATE SCHEMA own AUTHORIZATION " + quoted)
	if err := run("CREATE TABLE own.bait (seq bigint, commit_seq bigint)"); err != nil {
		t.Fatal(err)
	}
	if err := run("CREATE TRIGGER t AFTER INSERT ON own.bait FOR EACH ROW EXECUTE FUNCTION public.assign_audit_instance_commit_seq()"); err == nil {
		t.Error("server role attached an owner-rights trigger function to its own table")
	}
	exec("DROP SCHEMA own CASCADE")

	// Credential rollouts replace HIKYO_DB, so the server's own login must not pass as one.
	if proof, err := db.VerifyPostgresSource(ctx, role.DSN); err == nil || proof != nil {
		t.Error("the server's own login was approved to replace the owner")
	}
	if _, err := db.VerifyPostgresSource(ctx, ownerDSN); err != nil {
		t.Errorf("owner refused beside a separate server role: %v", err)
	}

	// Neither of these makes the login look over-privileged at the next start.
	for _, statement := range []string{"ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO PUBLIC", "ALTER ROLE CURRENT_USER SET TimeZone = 'Asia/Tokyo'"} {
		if err := run(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := upgrade.GrantRuntimeRole(ctx, gate, role); err != nil {
		t.Errorf("one injected statement blocks the next start: %v", err)
	}

	// Pruning keeps the owner's minimum ages and class list, whatever the caller claims.
	exec("ALTER TABLE audit_instance_events DISABLE TRIGGER USER")
	for i, row := range []struct {
		id, kind string
		days     int
	}{{"access-100", "secret.fetched", 100}, {"access-10", "secret.fetched", 10}, {"access-85", "secret.fetched", 85}, {"security-100", "auth.login", 100}, {"security-400", "auth.login", 400}} {
		exec(`INSERT INTO audit_instance_events (id,type,schema_version,occurred_at,occurred_asserted,recorded_at,actor_class,outcome,origin,payload,commit_seq)
 VALUES ($1,$2,1,now(),false,now()-make_interval(days => $3),'system','success','system','{}',$4)`, row.id, row.kind, row.days, 1_000_000+i)
	}
	exec("ALTER TABLE audit_tenant_events DISABLE TRIGGER USER")
	for i, row := range []struct {
		org  string
		days int
	}{{"org_a", 10}, {"org_a", 400}, {"org_b", 10}, {"org_b", 400}, {"org_b", 401}} {
		exec(`INSERT INTO audit_tenant_events (id,type,schema_version,occurred_at,occurred_asserted,recorded_at,actor_class,outcome,origin,payload,commit_seq,scope_class,org_id)
 VALUES ($1,'auth.login',1,now(),false,now()-make_interval(days => $2),'system','success','system','{}',$3,'org',$4)`, fmt.Sprintf("%s-%d", row.org, row.days), row.days, 1_000_000+i, row.org)
	}
	exec("ALTER TABLE audit_tenant_events ENABLE TRIGGER USER")
	exec("ALTER TABLE audit_instance_events ENABLE TRIGGER USER")
	now := pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true}
	// The caller also picks its session time zone, which must not move the minimum by the 14 days this one can.
	// Its fake daylight time ran from about 120 to 50 days ago, whatever today is.
	day := time.Now().UTC().YearDay()
	if err := run(fmt.Sprintf("SET timezone = 'AAA-167BBB167,J%d/0,J%d/0'", 1+(day+245)%365, 1+(day+315)%365)); err != nil {
		t.Fatal(err)
	}
	// The sweep lists expired units and then prunes them one by one.
	q, types := pggen.New(db.PG()), `["secret.fetched","auth.login"]`
	after := pgtype.Timestamptz{Time: time.Unix(0, 0), Valid: true}
	units, err := q.ListExpiredInstanceAuditUnits(ctx, pggen.ListExpiredInstanceAuditUnitsParams{AccessTypes: types, AccessCutoffTime: now, SecurityCutoffTime: now, AfterTime: after})
	if err != nil {
		t.Fatal(err)
	}
	for _, unit := range units {
		if _, err := q.PruneInstanceAuditRetention(ctx, pggen.PruneInstanceAuditRetentionParams{Unit: unit.Unit, AccessTypes: types, AccessCutoffTime: now, SecurityCutoffTime: now}); err != nil {
			t.Fatal(err)
		}
	}
	// Row-level security hides tenant rows from this login without an error, so
	// count what the sweep's own transaction lists and deletes in every org.
	var visible int
	if err := db.PG().QueryRow(ctx, "SELECT count(*) FROM audit_tenant_events").Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("server role sees %d tenant rows without a scope: %v", visible, err)
	}
	tx, err := db.BeginPostgres(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tq := pggen.New(tx)
	tenantUnits, err := tq.ListExpiredTenantAuditUnits(ctx, pggen.ListExpiredTenantAuditUnitsParams{AccessTypes: types, AccessCutoffTime: now, SecurityCutoffTime: now, AfterTime: after})
	if err != nil {
		t.Fatal(err)
	}
	listed, deleted := map[string]int{}, map[string]int{}
	for _, unit := range tenantUnits {
		listed[unit.OrgID]++
		rows, err := tq.PruneTenantAuditRetention(ctx, pggen.PruneTenantAuditRetentionParams{OrgID: unit.OrgID, Unit: unit.Unit, AccessTypes: types, AccessCutoffTime: now, SecurityCutoffTime: now})
		if err != nil {
			t.Fatal(err)
		}
		deleted[unit.OrgID] += len(rows)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(listed, map[string]int{"org_a": 2, "org_b": 3}) || !maps.Equal(deleted, map[string]int{"org_a": 1, "org_b": 2}) {
		t.Fatalf("tenant units listed = %v, rows deleted = %v", listed, deleted)
	}
	var tenantLeft string
	if err := owner.PG().QueryRow(ctx, "SELECT string_agg(id, ' ' ORDER BY id) FROM audit_tenant_events").Scan(&tenantLeft); err != nil {
		t.Fatal(err)
	}
	if tenantLeft != "org_a-10 org_b-10" {
		t.Fatalf("tenant rows kept = %q", tenantLeft)
	}
	var left string
	if err := db.PG().QueryRow(ctx, "SELECT string_agg(id, ' ' ORDER BY id) FROM audit_instance_events WHERE id ~ '^(access|security)-'").Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != "access-10 access-85 security-100" {
		t.Fatalf("rows kept = %q, want the ones younger than the owner's minimums", left)
	}

	// With one DSN there is no floor row. A login that is only a member of the owner still prunes.
	exec("DELETE FROM audit_prune_floor")
	if _, err := pggen.New(db.PG()).PruneInstanceAuditRetention(ctx, prune); err == nil {
		t.Error("server role pruned without the owner's minimum ages")
	}
	// So does one that may DELETE from both trails anyway, as with one DSN and rights set by hand.
	exec("GRANT DELETE ON audit_tenant_events TO " + quoted)
	if _, err := pggen.New(db.PG()).PruneInstanceAuditRetention(ctx, prune); err == nil {
		t.Error("DELETE on one trail lifted the minimum ages of the other")
	}
	exec("GRANT DELETE ON audit_instance_events TO " + quoted)
	if _, err := pggen.New(db.PG()).PruneInstanceAuditRetention(ctx, prune); err != nil {
		t.Errorf("login with DELETE on the trails cannot prune: %v", err)
	}
	exec("REVOKE DELETE ON audit_tenant_events, audit_instance_events FROM " + quoted)
	exec("GRANT " + pgx.Identifier{owner.PG().Config().ConnConfig.User}.Sanitize() + " TO " + quoted)
	if _, err := pggen.New(db.PG()).PruneInstanceAuditRetention(ctx, prune); err != nil {
		t.Errorf("member of the owner cannot prune: %v", err)
	}
}
