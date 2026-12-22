package store_test

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/store"
	storetx "github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// roundTrips records everything pgx sends as its own round trip.
type roundTrips struct{ sent []string }

func (r *roundTrips) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.sent = append(r.sent, data.SQL)
	return ctx
}
func (r *roundTrips) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	r.sent = append(r.sent, "batch")
	return ctx
}
func (r *roundTrips) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	r.sent = append(r.sent, "prepare "+data.SQL)
	return ctx
}
func (*roundTrips) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData)     {}
func (*roundTrips) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*roundTrips) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}
func (*roundTrips) TracePrepareEnd(context.Context, *pgx.Conn, pgx.TracePrepareEndData) {}

// LT12 (issue #1620): admission costs one round trip besides BEGIN, and a
// transaction that only reads takes no transaction ID.
func TestPostgresAdmissionCost(t *testing.T) {
	t.Parallel()
	db := postgresTestDB(t)
	trips := &roundTrips{}
	traced := store.TracePostgres(t, db, trips)
	ctx := t.Context()
	inRead := func(context.Context, store.ReadRepos, *authz.TxAuthorizer) error { return nil }
	inWrite := func(context.Context, store.Repos, *authz.TxAuthorizer) error { return nil }
	for name, run := range map[string]func() error{
		"read":  func() error { return storetx.Read(ctx, traced, inRead) },
		"write": func() error { return storetx.Write(ctx, traced, inWrite) },
	} {
		// The first use of a statement on a connection also prepares it.
		if err := run(); err != nil {
			t.Fatal(err)
		}
		trips.sent = nil
		if err := run(); err != nil {
			t.Fatal(err)
		}
		if len(trips.sent) != 3 {
			t.Errorf("%s sent %d round trips, want BEGIN, admission and COMMIT: %q", name, len(trips.sent), trips.sent)
		}
	}

	err := storetx.Read(ctx, traced, func(ctx context.Context, _ store.ReadRepos, _ *authz.TxAuthorizer) error {
		var readers, writers int
		if err := db.PG().QueryRow(ctx, `SELECT count(*), count(backend_xid) FROM pg_stat_activity
 WHERE datname=current_database() AND state='idle in transaction'`).Scan(&readers, &writers); err != nil {
			return err
		}
		if readers != 1 || writers != 0 {
			t.Errorf("open transactions = %d, with a transaction ID = %d; want 1 and 0", readers, writers)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := traced.BeginPostgres(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var unassigned bool
	var mode string
	if err := tx.QueryRow(ctx, `SELECT pg_current_xact_id_if_assigned() IS NULL, current_setting('transaction_read_only')`).Scan(&unassigned, &mode); err != nil {
		t.Fatal(err)
	}
	if !unassigned || mode != "on" {
		t.Errorf("read transaction: no transaction ID=%v read_only=%s", unassigned, mode)
	}
}

// BenchmarkPostgresReadAdmission is an empty tx.Read, so it measures what every
// transaction pays before its own work. Set the client count with -cpu.
func BenchmarkPostgresReadAdmission(b *testing.B) {
	// CI benchmark smoke does not provision PostgreSQL.
	if os.Getenv("HIKYO_TEST_POSTGRES_DSN") == "" {
		b.Skip("optional PostgreSQL benchmark: HIKYO_TEST_POSTGRES_DSN not set")
	}
	db := postgresTestDB(b)
	read := func(context.Context, store.ReadRepos, *authz.TxAuthorizer) error { return nil }
	const nextXID = `SELECT pg_snapshot_xmax(pg_current_snapshot())::text::bigint`
	var before, after int64
	if err := db.PG().QueryRow(b.Context(), nextXID).Scan(&before); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if err := storetx.Read(b.Context(), db, read); err != nil {
				b.Error(err)
				return
			}
		}
	})
	b.StopTimer()
	if err := db.PG().QueryRow(b.Context(), nextXID).Scan(&after); err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(after-before)/float64(b.N), "xids/op")
}
