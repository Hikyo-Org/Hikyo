package testfixture

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

// Template databases are named hikyo_tmpl_<random>: one per test binary and
// server, so parallel packages on one server never share a template.
const postgresTemplatePrefix = "hikyo_tmpl_"

// postgresTemplateMark is each template's database comment. Reaping requires
// it, so a same-role database that only shares the prefix is never dropped.
const postgresTemplateMark = "hikyo schema template; dropped once its owner session ends"

// templateOwners hold one session per template for the binary's lifetime. A
// template is live exactly while a session with its name as application_name
// exists; the process exit that ends the session is what makes it stale.
var templateOwners struct {
	sync.Mutex
	sessions []*pgx.Conn
}

// postgresServer identifies the server a DSN reaches, without its database.
func postgresServer(dsn string) (string, error) {
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		return "", errors.New("PostgreSQL schema template needs a postgres:// URL DSN")
	}
	return parsed.User.Username() + "@" + parsed.Host + "?" + parsed.RawQuery, nil
}

// postgresDSN returns dsn with its database replaced by name. pgx lets a
// dbname or database query option override the path, so both are dropped.
func postgresDSN(dsn, name string) (string, error) {
	parsed, err := url.Parse(dsn)
	if err != nil {
		return "", err
	}
	parsed.Path = "/" + name
	query := parsed.Query()
	query.Del("dbname")
	query.Del("database")
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

// postgresDatabase is the database pgx actually connects to for dsn.
func postgresDatabase(dsn string) (string, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return "", err
	}
	if config.Database == "" || config.Database == "postgres" {
		return "", errors.New("PostgreSQL DSN names no single test database")
	}
	return config.Database, nil
}

// maintenance connects to the server's postgres database, never to a template
// or to the database being replaced. application, when set, names the session.
func maintenance(ctx context.Context, dsn, application string) (*pgx.Conn, error) {
	admin, err := postgresDSN(dsn, "postgres")
	if err != nil {
		return nil, err
	}
	config, err := pgx.ParseConfig(admin)
	if err != nil {
		return nil, err
	}
	if application != "" {
		config.RuntimeParams["application_name"] = application
		// An owner session idles for the whole test binary; a server idle timeout
		// would end it and let another build drop the template still in use.
		config.RuntimeParams["idle_session_timeout"] = "0"
		config.RuntimeParams["idle_in_transaction_session_timeout"] = "0"
	}
	return pgx.ConnectConfig(ctx, config)
}

// buildPostgresTemplate opens the template's owner session first, so the
// template is never without one, then creates the database, has migrate
// migrate it and closes it to connections. A test binary has no hook at exit,
// so it first drops, best effort, this role's templates whose owner session
// has ended.
func buildPostgresTemplate(ctx context.Context, dsn string, migrate func(upgrade.Config) error) (string, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s%x", postgresTemplatePrefix, suffix)
	owner, err := maintenance(ctx, dsn, name)
	if err != nil {
		return "", err
	}
	rows, err := owner.Query(ctx, `SELECT d.datname FROM pg_database d
		WHERE starts_with(d.datname, $1) AND d.datdba = (SELECT oid FROM pg_roles WHERE rolname = current_user)
		AND shobj_description(d.oid, 'pg_database') = $2
		AND NOT EXISTS (SELECT 1 FROM pg_stat_activity a WHERE a.application_name = d.datname)`, postgresTemplatePrefix, postgresTemplateMark)
	if err == nil {
		stale, _ := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, database := range stale {
			// Best effort: a concurrent build may drop it first.
			_, _ = owner.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{database}.Sanitize())
		}
	}
	ident := pgx.Identifier{name}.Sanitize()
	_, err = owner.Exec(ctx, "CREATE DATABASE "+ident)
	created := err == nil
	if err == nil {
		_, err = owner.Exec(ctx, "COMMENT ON DATABASE "+ident+" IS "+quoteLiteral(postgresTemplateMark))
	}
	var templateDSN string
	if err == nil {
		templateDSN, err = postgresDSN(dsn, name)
	}
	if err == nil {
		err = migrate(upgrade.Config{Engine: releaseidentity.Postgres, DSN: templateDSN})
	}
	if err == nil {
		_, err = owner.Exec(ctx, "ALTER DATABASE "+ident+" WITH ALLOW_CONNECTIONS false")
	}
	if err != nil && created {
		// Any failure after CREATE drops the database, marked or not. This outlives
		// the build deadline but never waits on a dead server forever.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		_, dropErr := owner.Exec(cleanup, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
		cancel()
		err = errors.Join(err, dropErr)
	}
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return "", errors.Join(err, owner.Close(cleanup))
	}
	templateOwners.Lock()
	templateOwners.sessions = append(templateOwners.sessions, owner)
	templateOwners.Unlock()
	return name, nil
}

// clonePostgresTemplate replaces the caller's database, which must still be
// empty, with a clone of the template under the same name. PostgreSQL itself
// refuses a template with an attached session, and the plain DROP refuses a
// database that any other session still uses. A stock server's template1 holds
// no user objects, so a new test database shows none; one that does was
// populated after creation.
func clonePostgresTemplate(ctx context.Context, dsn, template string) error {
	name, err := postgresDatabase(dsn)
	if err != nil {
		return err
	}
	target, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	var populated bool
	err = target.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_toast%')
		OR EXISTS (SELECT 1 FROM pg_namespace WHERE nspname NOT IN ('public', 'information_schema') AND nspname NOT LIKE 'pg\_%')
		OR EXISTS (SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname NOT IN ('pg_catalog', 'information_schema'))
		OR EXISTS (SELECT 1 FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace WHERE n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_%')
		OR EXISTS (SELECT 1 FROM pg_extension WHERE extname <> 'plpgsql')
		OR EXISTS (SELECT 1 FROM pg_largeobject_metadata)
		OR EXISTS (SELECT 1 FROM pg_collation c JOIN pg_namespace n ON n.oid = c.collnamespace WHERE n.nspname NOT IN ('pg_catalog', 'information_schema'))`).Scan(&populated)
	if err := errors.Join(err, target.Close(ctx)); err != nil {
		return err
	}
	if populated {
		return fmt.Errorf("PostgreSQL database %q already holds objects; PrepareTemplate never replaces one a test populated", name)
	}
	conn, err := maintenance(ctx, dsn, "")
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := conn.Exec(ctx, "DROP DATABASE "+ident); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+ident+" TEMPLATE "+pgx.Identifier{template}.Sanitize()); err != nil {
		// Leave the caller an empty database again, so its cleanup still finds one,
		// without waiting on an unresponsive server forever.
		recreate, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, recreateErr := conn.Exec(recreate, "CREATE DATABASE "+ident)
		return errors.Join(fmt.Errorf("clone PostgreSQL schema template %q; if it no longer exists, its owner session ended: %w", template, err), recreateErr)
	}
	return nil
}

// quoteLiteral quotes a constant for a SQL string literal; COMMENT ON takes no
// bind parameters.
func quoteLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}
