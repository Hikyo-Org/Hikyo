package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"

	"modernc.org/sqlite"
)

// cachedSQLiteDriver is modernc's driver with prepared statements kept per
// connection. The plain driver parses and plans every statement on every call,
// which costs more than running it for most reads. pgx already does the same
// for PostgreSQL.
const cachedSQLiteDriver = "hikyo-sqlite"

// The SQL texts are generated constants, except for expanded IN lists. The
// bound keeps those from growing a long-lived connection without limit.
const sqliteStatementsPerConnection = 256

func init() { sql.Register(cachedSQLiteDriver, sqliteStatementDriver{&sqlite.Driver{}}) }

type sqliteNativeConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
	sqlite.HookRegisterer
}

type sqliteNativeStatement interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

type sqliteNativeRows interface {
	driver.RowsColumnScanner
	driver.RowsColumnTypeDatabaseTypeName
	driver.RowsColumnTypeLength
	driver.RowsColumnTypeNullable
	driver.RowsColumnTypePrecisionScale
	driver.RowsColumnTypeScanType
}

type sqliteStatementDriver struct{ driver.Driver }

func (d sqliteStatementDriver) Open(dsn string) (driver.Conn, error) {
	opened, err := d.Driver.Open(dsn)
	if err != nil {
		return nil, err
	}
	conn, ok := opened.(sqliteNativeConn)
	if !ok {
		return nil, errors.Join(errors.New("store: unsupported sqlite connection"), opened.Close())
	}
	return &sqliteStatementConn{sqliteNativeConn: conn, idle: map[string]sqliteNativeStatement{}}, nil
}

// sqliteStatementConn holds only idle statements. A statement leaves the map
// while it runs, so a second use of the same SQL during an open result set gets
// its own statement. database/sql serializes every call on a connection.
type sqliteStatementConn struct {
	sqliteNativeConn
	idle map[string]sqliteNativeStatement
}

// Unwrap lets modernc's connection helpers, such as sqlite.Limit, see through
// the cache.
func (c *sqliteStatementConn) Unwrap() driver.Conn { return c.sqliteNativeConn }

func (c *sqliteStatementConn) take(ctx context.Context, query string) (sqliteNativeStatement, error) {
	if statement, ok := c.idle[query]; ok {
		delete(c.idle, query)
		return statement, nil
	}
	prepared, err := c.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	statement, ok := prepared.(sqliteNativeStatement)
	if !ok {
		return nil, errors.Join(errors.New("store: unsupported sqlite statement"), prepared.Close())
	}
	return statement, nil
}

// keep puts a statement that ran without error back in the cache, so a failed
// close has nothing left to report.
func (c *sqliteStatementConn) keep(query string, statement sqliteNativeStatement) {
	if _, ok := c.idle[query]; ok {
		_ = statement.Close()
		return
	}
	if len(c.idle) >= sqliteStatementsPerConnection {
		for evicted, old := range c.idle {
			delete(c.idle, evicted)
			_ = old.Close()
			break
		}
	}
	c.idle[query] = statement
}

func (c *sqliteStatementConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	statement, err := c.take(ctx, query)
	if err != nil {
		return nil, err
	}
	result, err := statement.ExecContext(ctx, args)
	if err != nil {
		// Finalizing repeats the statement's own error, so the first one is enough.
		_ = statement.Close()
		return nil, err
	}
	c.keep(query, statement)
	return result, nil
}

func (c *sqliteStatementConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	statement, err := c.take(ctx, query)
	if err != nil {
		return nil, err
	}
	opened, err := statement.QueryContext(ctx, args)
	if err != nil {
		_ = statement.Close()
		return nil, err
	}
	rows, ok := opened.(sqliteNativeRows)
	if !ok {
		return nil, errors.Join(errors.New("store: unsupported sqlite rows"), opened.Close(), statement.Close())
	}
	return &sqliteStatementRows{sqliteNativeRows: rows, conn: c, query: query, statement: statement}, nil
}

func (c *sqliteStatementConn) Close() error {
	var errs []error
	for _, statement := range c.idle {
		errs = append(errs, statement.Close())
	}
	clear(c.idle)
	return errors.Join(append(errs, c.sqliteNativeConn.Close())...)
}

type sqliteStatementRows struct {
	sqliteNativeRows
	conn      *sqliteStatementConn
	query     string
	statement sqliteNativeStatement
}

func (r *sqliteStatementRows) Close() error {
	err := r.sqliteNativeRows.Close()
	statement := r.statement
	r.statement = nil
	if statement == nil {
		return err
	}
	if err != nil {
		_ = statement.Close()
		return err
	}
	r.conn.keep(r.query, statement)
	return nil
}
