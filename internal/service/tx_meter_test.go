package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
	"modernc.org/sqlite"

	"github.com/Hikyo-Org/hikyo/internal/store"
)

// txMeter records what an operation sends to the datastore: how many
// transactions it opens and which statements it runs, in order. SQLite is
// observed at the driver and PostgreSQL on the wire, so a transaction opened
// anywhere (service, keyring, denial flush) is counted.
type txMeter struct {
	mu         sync.Mutex
	txs        int
	statements []string
	prepared   map[string]string // PostgreSQL statement name -> sqlc name
}

type meterReading struct {
	txs        int
	statements []string
}

// measure returns what fn sent. Metered tests are not parallel: the SQLite
// driver is registered once per process.
func (m *txMeter) measure(fn func()) meterReading {
	m.mu.Lock()
	m.txs, m.statements = 0, nil
	m.mu.Unlock()
	fn()
	m.mu.Lock()
	defer m.mu.Unlock()
	return meterReading{txs: m.txs, statements: m.statements}
}

func (m *txMeter) begin() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.txs++
}

func (m *txMeter) statement(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.statements = append(m.statements, name)
}

var sqlcName = regexp.MustCompile(`-- name: (\w+)`)

// statementName is a query's sqlc name, or its text for the few that have none.
func statementName(query string) string {
	if match := sqlcName.FindStringSubmatch(query); match != nil {
		return match[1]
	}
	return strings.Join(strings.Fields(query), " ")
}

const meteredSQLite = "hikyo-tx-meter"

var sqliteMeter = &txMeter{}

func init() { sql.Register(meteredSQLite, meteredDriver{&sqlite.Driver{}}) }

type meteredDriver struct{ driver.Driver }

func (d meteredDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.Driver.Open(name)
	return meteredConn{conn}, err
}

type meteredConn struct{ driver.Conn }

func (c meteredConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	sqliteMeter.begin()
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

func (c meteredConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	sqliteMeter.statement(statementName(query))
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c meteredConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	sqliteMeter.statement(statementName(query))
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

// Write receives one traced protocol message per call.
func (m *txMeter) Write(line []byte) (int, error) {
	parts := strings.SplitN(string(line), "\t", 4)
	if len(parts) < 4 || parts[0] != "F" {
		return len(line), nil
	}
	switch parts[1] {
	case "Parse":
		if name, query, ok := strings.Cut(parts[3], `" "`); ok {
			m.mu.Lock()
			m.prepared[strings.Trim(strings.TrimSpace(name), `"`)] = statementName(query)
			m.mu.Unlock()
		}
	case "Query":
		switch text := strings.Trim(strings.TrimSpace(parts[3]), `"`); {
		case strings.HasPrefix(strings.ToLower(text), "begin"):
			m.begin()
		case text == "commit", text == "rollback":
		default:
			m.statement(statementName(text))
		}
	case "Bind":
		fields := strings.Fields(parts[3]) // portal, statement, ...
		name := strings.Trim(fields[1], `"`)
		m.mu.Lock()
		if known, ok := m.prepared[name]; ok {
			name = known
		}
		m.statements = append(m.statements, name)
		m.mu.Unlock()
	}
	return len(line), nil
}

// meteredConfig opens engine on the metered path; meterFor then returns the
// meter that observes the opened database.
func meteredConfig(t testing.TB, engine store.Engine) store.Config {
	t.Helper()
	if engine == store.EnginePostgres {
		cfg := selfConfigPostgres(t)
		cfg.PostgresPoolMax = 3
		return cfg
	}
	return store.Config{Engine: engine, Path: filepath.Join(t.TempDir(), "metered.db"), SQLiteDriver: meteredSQLite}
}

func meterFor(t testing.TB, db *store.DB) *txMeter {
	t.Helper()
	if db.Engine() == store.EngineSQLite {
		return sqliteMeter
	}
	m := &txMeter{prepared: map[string]string{}}
	var held []*pgxpool.Conn
	for range db.PG().Config().MaxConns {
		conn, err := db.PG().Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		conn.Conn().PgConn().Frontend().Trace(m, pgproto3.TracerOptions{SuppressTimestamps: true})
		held = append(held, conn)
	}
	for _, conn := range held {
		conn.Release()
	}
	return m
}
