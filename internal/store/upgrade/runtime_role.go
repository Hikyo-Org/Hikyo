package upgrade

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/jackc/pgx/v5"
)

// RuntimeRole is what the owner connection fixes for the server's own role.
type RuntimeRole struct {
	DSN string
	// Minimum audit ages, and the JSON list of event types in the access class.
	AccessDays, SecurityDays int
	AccessTypes              string
}

// runtimeTableGrants lists every table that does not get the ordinary
// SELECT, INSERT, UPDATE, DELETE. The database, not the server, enforces it.
var runtimeTableGrants = map[string]string{
	"audit_tenant_events":   "SELECT, INSERT",
	"audit_instance_events": "SELECT, INSERT",
	"audit_prune_floor":     "SELECT",
	"goose_db_version":      "SELECT",
	"upgrade_pending":       "SELECT",
	"upgrade_nonces":        "SELECT",
	// Admission's ROW SHARE table lock needs a table-level right. INSERT gives no stronger
	// lock than ROW EXCLUSIVE, and the primary key and check refuse a second row.
	// UPDATE (singleton) is for the previous release, whose FOR SHARE needs it.
	"upgrade_control": "SELECT, INSERT, UPDATE (singleton)",
	// Whoever holds the server's login must not lower or delete a protocol floor.
	"encrypted_webhook_protocol_floors": "SELECT, INSERT",
}

// GrantRuntimeRole gives the login in role.DSN exactly the rights a running server
// needs, using the owner connection and the migration lock. It refuses a login
// that would keep more: the split would then protect nothing.
func GrantRuntimeRole(ctx context.Context, owner Config, role RuntimeRole) error {
	if owner.Engine != releaseidentity.Postgres {
		return errors.New("upgrade: a server database role needs PostgreSQL")
	}
	// The postmaster start time tells a server from its clone, and is readable by every role.
	const place = "SELECT current_user, current_database(), extract(epoch FROM pg_postmaster_start_time())::text"
	var name, database, started string
	db, err := open(Config{Engine: releaseidentity.Postgres, DSN: role.DSN}, true)
	if err != nil {
		return errors.New("upgrade: HIKYO_DB_RUNTIME is not a usable PostgreSQL DSN")
	}
	var switched bool
	err = db.QueryRowContext(ctx, place+", session_user <> current_user").Scan(&name, &database, &started, &switched)
	if err = errors.Join(err, db.Close()); err != nil {
		return fmt.Errorf("upgrade: connect with HIKYO_DB_RUNTIME: %w", err)
	}
	// SET ROLE NONE would return to the login, whose rights nobody checked.
	if switched {
		return errors.New("upgrade: HIKYO_DB_RUNTIME must not switch to another role")
	}
	return WithLock(ctx, owner, func(s *Session) error {
		return s.transaction(ctx, func() error {
			var ownerName, ownerDatabase, ownerStarted, schema string
			if err := s.conn.QueryRowContext(ctx, place).Scan(&ownerName, &ownerDatabase, &ownerStarted); err != nil {
				return err
			}
			if err := s.conn.QueryRowContext(ctx, "SELECT coalesce(current_schema(), '')").Scan(&schema); err != nil {
				return err
			}
			// Ordinary functions run with the caller's rights. SECURITY DEFINER ones run as the owner, so only the two named below.
			var functions string
			if err := s.conn.QueryRowContext(ctx, `SELECT string_agg(oid::regprocedure::text, ', ') FROM pg_proc
 WHERE pronamespace = 'public'::regnamespace AND NOT prosecdef`).Scan(&functions); err != nil {
				return err
			}
			// For another role than the owner, PostgreSQL only warns and leaves the rights as they are.
			var foreign bool
			if err := s.conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM (
 SELECT relowner AS owner FROM pg_class WHERE relnamespace = 'public'::regnamespace
 UNION ALL SELECT proowner FROM pg_proc WHERE pronamespace = 'public'::regnamespace) o WHERE NOT pg_has_role(o.owner, 'USAGE'))`).Scan(&foreign); err != nil {
				return err
			}
			switch {
			case ownerDatabase != database || ownerStarted != started:
				return errors.New("upgrade: HIKYO_DB and HIKYO_DB_RUNTIME must reach the same database")
			case ownerName == name:
				return errors.New("upgrade: HIKYO_DB_RUNTIME must use another role than HIKYO_DB")
			case schema != "public":
				return errors.New("upgrade: HIKYO_DB_RUNTIME needs Hikyo's tables in the public schema")
			case foreign:
				return errors.New("upgrade: HIKYO_DB_RUNTIME needs HIKYO_DB to own Hikyo's tables and functions")
			}
			quoted, quotedDatabase := pgx.Identifier{name}.Sanitize(), pgx.Identifier{database}.Sanitize()
			// Revoke first, so rights added by hand do not survive.
			statements := []string{
				"REVOKE CREATE ON SCHEMA public FROM PUBLIC, " + quoted,
				"REVOKE CREATE, TEMPORARY ON DATABASE " + quotedDatabase + " FROM PUBLIC, " + quoted,
				"REVOKE ALL ON ALL TABLES IN SCHEMA public FROM PUBLIC, " + quoted,
				"REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM PUBLIC, " + quoted,
				"REVOKE ALL ON ALL FUNCTIONS IN SCHEMA public FROM PUBLIC, " + quoted,
				"GRANT USAGE ON SCHEMA public TO " + quoted,
				"GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO " + quoted,
				"GRANT SELECT, USAGE ON ALL SEQUENCES IN SCHEMA public TO " + quoted,
				"REVOKE USAGE ON SEQUENCE goose_db_version_id_seq FROM " + quoted,
				"GRANT EXECUTE ON FUNCTION prune_tenant_audit, prune_instance_audit, " + functions + " TO " + quoted,
			}
			for table, rights := range runtimeTableGrants {
				statements = append(statements, "REVOKE ALL ON "+table+" FROM "+quoted, "GRANT "+rights+" ON "+table+" TO "+quoted)
			}
			for _, statement := range statements {
				if _, err := s.conn.ExecContext(ctx, statement); err != nil {
					return fmt.Errorf("upgrade: grant rights to database role %q: %w", name, err)
				}
			}
			if _, err := s.conn.ExecContext(ctx, `INSERT INTO audit_prune_floor (singleton, access_days, security_days, access_types) VALUES (1, $1, $2, $3)
 ON CONFLICT (singleton) DO UPDATE SET access_days = excluded.access_days, security_days = excluded.security_days, access_types = excluded.access_types`,
				role.AccessDays, role.SecurityDays, role.AccessTypes); err != nil {
				return err
			}
			return s.checkRuntimeRole(ctx, name)
		})
	})
}

// checkRuntimeRole reads the effective rights after the grants, before commit.
// Any membership is refused: a member can SET ROLE to whatever the group may do.
// The owner's REVOKE leaves rights that another role granted, so those are refused.
// Default privileges are ignored: any role can set its own, so one injected
// statement could otherwise block every later start.
func (s *Session) checkRuntimeRole(ctx context.Context, name string) error {
	var excess string
	if err := s.conn.QueryRowContext(ctx, `SELECT concat_ws(', ',
 CASE WHEN r.rolsuper THEN 'SUPERUSER' END, CASE WHEN r.rolbypassrls THEN 'BYPASSRLS' END,
 CASE WHEN r.rolcreaterole THEN 'CREATEROLE' END, CASE WHEN r.rolreplication THEN 'REPLICATION' END,
 CASE WHEN has_parameter_privilege(r.oid, 'session_replication_role', 'SET') THEN 'SET on session_replication_role' END,
 CASE WHEN EXISTS (SELECT 1 FROM pg_auth_members m WHERE m.member = r.oid) THEN 'membership of another role' END,
 CASE WHEN has_schema_privilege(r.oid, 'public', 'CREATE') THEN 'CREATE on schema public' END,
 CASE WHEN has_database_privilege(r.oid, current_database(), 'CREATE') THEN 'CREATE on the database' END,
 CASE WHEN has_database_privilege(r.oid, current_database(), 'TEMPORARY') THEN 'TEMPORARY on the database' END,
 CASE WHEN EXISTS (SELECT 1 FROM pg_shdepend d WHERE d.refclassid = 'pg_authid'::regclass AND d.refobjid = r.oid AND d.deptype = 'o'
   AND d.classid <> 'pg_default_acl'::regclass
   AND d.dbid IN (0, (SELECT oid FROM pg_database WHERE datname = current_database()))) THEN 'ownership of database objects' END,
 CASE WHEN EXISTS (SELECT 1 FROM (
   SELECT relowner AS owner, relacl AS acl FROM pg_class WHERE relnamespace = 'public'::regnamespace
   UNION ALL SELECT c.relowner, a.attacl FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relnamespace = 'public'::regnamespace
   UNION ALL SELECT proowner, proacl FROM pg_proc WHERE pronamespace = 'public'::regnamespace) o, aclexplode(o.acl) g
   WHERE g.grantee IN (0, r.oid) AND g.grantor <> o.owner) THEN 'rights in schema public that a role other than the owner granted' END)
 FROM pg_roles r WHERE r.rolname = $1`, name).Scan(&excess); err != nil {
		return err
	}
	if excess != "" {
		return fmt.Errorf("upgrade: database role %q in HIKYO_DB_RUNTIME must not have: %s", name, excess)
	}
	for table, rights := range runtimeTableGrants {
		for _, privilege := range []string{"INSERT", "UPDATE", "DELETE", "TRUNCATE"} {
			if strings.Contains(rights, privilege) {
				continue
			}
			var held bool
			if err := s.conn.QueryRowContext(ctx, "SELECT has_table_privilege($1, $2, $3)", name, "public."+table, privilege).Scan(&held); err != nil {
				return err
			}
			if held {
				return fmt.Errorf("upgrade: database role %q in HIKYO_DB_RUNTIME must not have %s on %s", name, privilege, table)
			}
		}
	}
	return nil
}
