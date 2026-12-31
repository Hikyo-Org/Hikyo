package testfixture

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

// Each PrepareTemplate owns one database named hikyo_fixture_<random>, cloned
// from the template and dropped when its test ends.
const postgresFixturePrefix = "hikyo_fixture_"

// postgresFixtureMark plus the template's name is each fixture database's
// comment. A test process that dies skips its cleanups, so a later build reaps
// the marked fixtures of a template whose owner session has ended.
// shortcut: a lost owner session (a server restart, a terminated backend) looks
// like an ended process, so an idle fixture of a live test can be dropped; hold
// a session per fixture if that ever bites.
const postgresFixtureMark = "hikyo test fixture of schema template "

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
// dbname or database query option override the path, so both are dropped. The
// query is filtered pair by pair, never re-encoded: url.Values.Encode writes a
// space as +, which a DSN query does not decode.
func postgresDSN(dsn, name string) (string, error) {
	parsed, err := url.Parse(dsn)
	if err != nil {
		return "", err
	}
	parsed.Path = "/" + name
	var kept []string
	for _, pair := range strings.Split(parsed.RawQuery, "&") {
		key, _, _ := strings.Cut(pair, "=")
		if unescaped, err := url.QueryUnescape(key); pair == "" || (err == nil && (unescaped == "dbname" || unescaped == "database")) {
			continue
		}
		kept = append(kept, pair)
	}
	parsed.RawQuery = strings.Join(kept, "&")
	return parsed.String(), nil
}

// maintenance connects to the server's postgres database, never to a template
// or to a test's database. application, when set, names the session.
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
// has ended, and the unused fixtures of such templates.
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
	// No FORCE below: PostgreSQL itself refuses to drop a database in use.
	rows, err := owner.Query(ctx, `SELECT d.datname FROM pg_database d
		WHERE d.datdba = (SELECT oid FROM pg_roles WHERE rolname = current_user)
		AND (starts_with(d.datname, $1) AND shobj_description(d.oid, 'pg_database') = $2
			AND NOT EXISTS (SELECT 1 FROM pg_stat_activity a WHERE a.application_name = d.datname)
		OR starts_with(d.datname, $3) AND starts_with(shobj_description(d.oid, 'pg_database'), $4)
			AND NOT EXISTS (SELECT 1 FROM pg_stat_activity a WHERE a.datname = d.datname
				OR a.application_name = substr(shobj_description(d.oid, 'pg_database'), length($4) + 1)))`,
		postgresTemplatePrefix, postgresTemplateMark, postgresFixturePrefix, postgresFixtureMark)
	if err == nil {
		stale, _ := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, database := range stale {
			// Best effort: a concurrent build may drop it first.
			_, _ = owner.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{database}.Sanitize())
		}
	}
	ident := pgx.Identifier{name}.Sanitize()
	_, err = owner.Exec(ctx, "CREATE DATABASE "+ident)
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
	if err != nil {
		// Any failure from CREATE on drops the name, marked or not, even when an
		// interrupted CREATE reported an error after the server made it. A fresh
		// session outlives a broken owner and the build deadline, but never waits
		// on a dead server forever. The random name is only ever this build's.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		dropper, connectErr := maintenance(cleanup, dsn, "")
		var dropErr error
		if connectErr == nil {
			_, dropErr = dropper.Exec(cleanup, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
			dropErr = errors.Join(dropErr, dropper.Close(cleanup))
		}
		cancel()
		err = errors.Join(err, connectErr, dropErr)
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

// clonePostgresTemplate creates the fixture's own database from the template
// and returns its DSN. dsn only identifies the server, role and options: the
// database it names is never connected to, so a caller's database is never
// touched. PostgreSQL itself refuses a template with an attached session. The
// database is dropped when t ends, under a name no other test can hold.
func clonePostgresTemplate(t testing.TB, dsn, template string) (string, error) {
	t.Helper()
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s%x", postgresFixturePrefix, suffix)
	target, err := postgresDSN(dsn, name)
	if err != nil {
		return "", err
	}
	ident := pgx.Identifier{name}.Sanitize()
	// Registered before CREATE: an interrupted CREATE may still have made the
	// database, and the name is this fixture's alone.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		conn, err := maintenance(ctx, dsn, "")
		if err == nil {
			_, err = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
			err = errors.Join(err, conn.Close(ctx))
		}
		if err != nil {
			t.Errorf("drop fixture database %q: %v", name, err)
		}
	})
	conn, err := maintenance(t.Context(), dsn, "")
	if err != nil {
		return "", err
	}
	_, err = conn.Exec(t.Context(), "CREATE DATABASE "+ident+" TEMPLATE "+pgx.Identifier{template}.Sanitize())
	if err != nil {
		err = fmt.Errorf("clone PostgreSQL schema template %q; if it no longer exists, its owner session ended: %w", template, err)
	} else {
		_, err = conn.Exec(t.Context(), "COMMENT ON DATABASE "+ident+" IS "+quoteLiteral(postgresFixtureMark+template))
	}
	if err := errors.Join(err, conn.Close(context.WithoutCancel(t.Context()))); err != nil {
		return "", err
	}
	return target, nil
}

// quoteLiteral quotes a constant for a SQL string literal; COMMENT ON takes no
// bind parameters.
func quoteLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}
