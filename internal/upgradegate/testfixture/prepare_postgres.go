package testfixture

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"hash/fnv"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

// Template databases are named hikyo_tmpl_<host>_<pid>_<random>: unique per
// test binary, so parallel packages on one server never share a template.
const postgresTemplatePrefix = "hikyo_tmpl_"

// postgresServer identifies the server a DSN reaches, without its database.
func postgresServer(dsn string) (string, error) {
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		return "", errors.New("PostgreSQL schema template needs a postgres:// URL DSN")
	}
	return parsed.User.Username() + "@" + parsed.Host + "?" + parsed.RawQuery, nil
}

// postgresDSN returns dsn with its database replaced by name.
func postgresDSN(dsn, name string) (string, error) {
	parsed, err := url.Parse(dsn)
	if err != nil {
		return "", err
	}
	parsed.Path = "/" + name
	return parsed.String(), nil
}

func postgresDatabase(dsn string) (string, error) {
	parsed, err := url.Parse(dsn)
	if err != nil {
		return "", err
	}
	name := strings.TrimPrefix(parsed.Path, "/")
	if name == "" || strings.Contains(name, "/") {
		return "", errors.New("PostgreSQL DSN names no single database")
	}
	return name, nil
}

// maintenance connects to the server's postgres database, never to a template
// or to the database being replaced.
func maintenance(ctx context.Context, dsn string) (*pgx.Conn, error) {
	admin, err := postgresDSN(dsn, "postgres")
	if err != nil {
		return nil, err
	}
	return pgx.Connect(ctx, admin)
}

// buildPostgresTemplate migrates a new template database through migrate and
// then closes it to connections, so no session can be attached while tests
// clone it. A test binary has no hook at exit, so it first drops the templates
// that exited processes on this host left; other hosts' templates stay.
func buildPostgresTemplate(ctx context.Context, dsn string, migrate func(upgrade.Config) error) (string, error) {
	conn, err := maintenance(ctx, dsn)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	host := postgresTemplatePrefix + hostTag() + "_"
	rows, err := conn.Query(ctx, "SELECT datname FROM pg_database WHERE starts_with(datname, $1)", host)
	if err != nil {
		return "", err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", err
	}
	for _, name := range names {
		fields := strings.Split(strings.TrimPrefix(name, host), "_")
		pid, err := strconv.Atoi(fields[0])
		if len(fields) != 2 || err != nil || pid == os.Getpid() || processAlive(pid) {
			continue
		}
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			return "", err
		}
	}
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s%d_%x", host, os.Getpid(), suffix)
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		return "", err
	}
	templateDSN, err := postgresDSN(dsn, name)
	if err == nil {
		err = migrate(upgrade.Config{Engine: releaseidentity.Postgres, DSN: templateDSN})
	}
	if err == nil {
		_, err = conn.Exec(ctx, "ALTER DATABASE "+ident+" WITH ALLOW_CONNECTIONS false")
	}
	var sessions int
	if err == nil {
		err = conn.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname=$1", name).Scan(&sessions)
	}
	if err == nil && sessions != 0 {
		err = fmt.Errorf("PostgreSQL schema template %q kept %d sessions after migrating", name, sessions)
	}
	if err != nil {
		_, dropErr := conn.Exec(context.WithoutCancel(ctx), "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
		return "", errors.Join(err, dropErr)
	}
	return name, nil
}

// clonePostgresTemplate replaces the caller's database, which must still be
// empty, with a clone of the template under the same name.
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
	err = target.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg_toast%' AND c.relkind IN ('r','p','v','m','S'))`).Scan(&populated)
	if err := errors.Join(err, target.Close(ctx)); err != nil {
		return err
	}
	if populated {
		return fmt.Errorf("PostgreSQL database %q already holds relations; PrepareTemplate never replaces one a test populated", name)
	}
	conn, err := maintenance(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var sessions int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname=$1", template).Scan(&sessions); err != nil {
		return err
	}
	if sessions != 0 {
		return fmt.Errorf("PostgreSQL schema template %q has %d sessions attached", template, sessions)
	}
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := conn.Exec(ctx, "DROP DATABASE "+ident+" WITH (FORCE)"); err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "CREATE DATABASE "+ident+" TEMPLATE "+pgx.Identifier{template}.Sanitize())
	return err
}

func hostTag() string {
	host, _ := os.Hostname()
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(host))
	return fmt.Sprintf("%08x", sum.Sum32())
}
